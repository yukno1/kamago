package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
)

const (
	defaultInvokeTimeout = 120 * time.Second
	maxAttempts          = 3 // _MAX_RETRIES=2 → attempts 1..3

	// permissionDeniedMessage is the fixed denial text from invocation.py:139-141.
	permissionDeniedMessage = "Permission denied by user. You may not execute this command. " +
		"Try an alternative approach or ask the user what to do."
)

var defaultBackoff = []time.Duration{2 * time.Second, 4 * time.Second}

// PermissionChecker mirrors permission.Manager.CheckAndWait. Declaring it
// here keeps tools independent of the permission package (no import cycle)
// while permission.Manager satisfies it structurally.
type PermissionChecker interface {
	CheckAndWait(ctx context.Context, runID, toolUseID, toolName, sessionID string, params map[string]any, emit func(protocol.Event)) (allowed bool, decision string)
}

// InvokeOptions carries injectable test knobs and the permission checker.
// Zero Timeout/Backoff fall back to the source defaults; tests inject 0
// backoff to keep retry cases fast.
type InvokeOptions struct {
	Timeout   time.Duration
	Backoff   []time.Duration
	Checker   PermissionChecker
	SessionID string
}

// InvokeTool runs the fixed 8-step pipeline from migration plan §5.4. It never
// returns an error: every failure becomes an error-typed Result after
// publishing the matching tool.call_* event. A deferred recover keeps that
// contract even if DecodeParams, CheckAndWait, or Publish panics.
func InvokeTool(ctx context.Context, reg *Registry, call llm.ToolCallBlock, bus *eventbus.Bus, runID string, opts InvokeOptions) (result Result) {
	t0 := time.Now()
	elapsed := func() int { return int(time.Since(t0).Milliseconds()) }
	defer func() {
		if r := recover(); r != nil {
			bus.Publish(ctx, protocol.ToolCallFailedEvent{
				Type: "tool.call_failed", Run: runID, ToolUseID: call.ID,
				ToolName: call.Name, ErrorClass: "runtime_error",
				ErrorMessage: "internal error", ElapsedMS: elapsed(), Attempt: 1,
				Ts: protocol.NowISO(),
			})
			result = Result{Content: "internal error", IsError: true, ErrorType: "runtime_error"}
		}
	}()

	bus.Publish(ctx, protocol.ToolCallStartedEvent{
		Type: "tool.call_started", Run: runID, ToolUseID: call.ID,
		ToolName: call.Name, Params: call.Input, Ts: protocol.NowISO(),
	})

	fail := func(class, msg string, attempt int) Result {
		bus.Publish(ctx, protocol.ToolCallFailedEvent{
			Type: "tool.call_failed", Run: runID, ToolUseID: call.ID,
			ToolName: call.Name, ErrorClass: class, ErrorMessage: msg,
			ElapsedMS: elapsed(), Attempt: attempt, Ts: protocol.NowISO(),
		})
		return Result{Content: msg, IsError: true, ErrorType: class}
	}

	tool := reg.Get(call.Name)
	if tool == nil {
		return fail("runtime_error", "unknown tool: "+call.Name, 1)
	}

	params, err := tool.DecodeParams(call.Input)
	if err != nil {
		return fail("schema_error", err.Error(), 1)
	}

	var paramMap map[string]any
	_ = json.Unmarshal(call.Input, &paramMap)
	if paramMap == nil {
		paramMap = map[string]any{}
	}

	if opts.Checker != nil {
		emit := func(ev protocol.Event) { bus.Publish(ctx, ev) }
		allowed, decision := opts.Checker.CheckAndWait(ctx, runID, call.ID, call.Name, opts.SessionID, paramMap, emit)
		if allowed {
			if decision != "auto_allow" {
				bus.Publish(ctx, protocol.PermissionGrantedEvent{
					Type: "permission.granted", Run: runID, ToolUseID: call.ID,
					Decision: decision, Ts: protocol.NowISO(),
				})
			}
		} else {
			if decision != "auto_deny" {
				bus.Publish(ctx, protocol.PermissionDeniedEvent{
					Type: "permission.denied", Run: runID, ToolUseID: call.ID,
					Decision: decision, Ts: protocol.NowISO(),
				})
			}
			return fail("permission_denied", permissionDeniedMessage, 1)
		}
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultInvokeTimeout
	}
	backoff := opts.Backoff
	if backoff == nil {
		backoff = defaultBackoff
	}

	for attempt := 1; attempt <= maxAttempts; attempt++ {
		type outcome struct {
			result Result
			err    error
		}
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		// Buffered(1) so the worker can always exit on timeout without leaking;
		// the outcome travels through the channel, giving a happens-before edge
		// and avoiding a data race with the timeout branch.
		outCh := make(chan outcome, 1)
		go func() {
			var o outcome
			defer func() {
				if r := recover(); r != nil {
					o.err = errors.New("tool panic")
				}
				outCh <- o
			}()
			o.result, o.err = tool.Invoke(attemptCtx, params)
		}()

		var out outcome
		select {
		case out = <-outCh:
			cancel()
			if ctx.Err() != nil {
				// Both channels were ready; prefer cancellation so a cancelled
				// run never reports a tool success.
				return fail("cancelled", "tool call cancelled", attempt)
			}
		case <-attemptCtx.Done():
			cancel()
			if ctx.Err() != nil {
				// Parent run was cancelled, not a per-attempt timeout.
				return fail("cancelled", "tool call cancelled", attempt)
			}
			return fail("timeout", "tool timed out after "+formatTimeout(timeout), attempt)
		}

		var class, msg string
		switch {
		case out.err != nil:
			var rl *RateLimitedError
			if errors.As(out.err, &rl) {
				class, msg = "rate_limited", out.err.Error()
			} else {
				class, msg = "runtime_error", out.err.Error()
			}
		case out.result.IsError:
			class = out.result.ErrorType
			if class == "" {
				class = "runtime_error"
			}
			msg = out.result.Content
		default:
			bus.Publish(ctx, protocol.ToolCallFinishedEvent{
				Type: "tool.call_finished", Run: runID, ToolUseID: call.ID,
				ToolName: call.Name, ElapsedMS: elapsed(), Output: out.result.Content,
				Ts: protocol.NowISO(),
			})
			return out.result
		}

		if isRetryable(class) && attempt <= maxAttempts-1 {
			fail(class, msg, attempt) // publishes the per-attempt tool.call_failed
			delay := time.Duration(0)
			if attempt-1 < len(backoff) {
				delay = backoff[attempt-1]
			}
			if delay > 0 {
				timer := time.NewTimer(delay)
				select {
				case <-ctx.Done():
					timer.Stop()
					// Cancellation during backoff must terminate the pipeline:
					// a next attempt would run the (side-effecting) tool with an
					// already-cancelled context. Python raises CancelledError here.
					return fail("cancelled", "tool call cancelled", attempt)
				case <-timer.C:
				}
			}
			continue
		}
		return fail(class, msg, attempt)
	}
	return fail("runtime_error", "internal error", maxAttempts)
}

func isRetryable(class string) bool {
	return class == "runtime_error" || class == "rate_limited"
}

func formatTimeout(d time.Duration) string {
	// Match Python f"{timeout}s": timeout is a float there, so whole values
	// still carry a ".0" (e.g. 120.0s).
	s := d.Seconds()
	text := strconv.FormatFloat(s, 'f', -1, 64)
	if s == float64(int64(s)) {
		text += ".0"
	}
	return text + "s"
}
