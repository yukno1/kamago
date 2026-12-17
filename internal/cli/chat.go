package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"

	"kama/internal/config"
	"kama/internal/protocol"
	"kama/internal/transport"
)

var decisionMap = map[string]string{
	"y": "allow_once",
	"a": "always_allow",
	"n": "deny_once",
	"d": "always_deny",
}

const permissionHint = "  y=allow once  a=always allow  n=deny once  d=always deny"
const decisionRetryHint = "  enter y (allow once), a (always allow), n (deny once), d (always deny)"

// ChatPrinter mirrors commands/chat.py:ChatPrinter. The pending permission id
// is read by the stdin loop, so it is guarded by a mutex.
type ChatPrinter struct {
	out    io.Writer
	errOut io.Writer
	// outMu serializes writes to out between the stdin goroutine (the "> "
	// prompt) and the event loop (printer output), so lines never interleave.
	outMu   sync.Mutex
	mu      sync.RWMutex
	inline  bool
	pending string
}

func (p *ChatPrinter) printPrompt() {
	p.outMu.Lock()
	defer p.outMu.Unlock()
	fmt.Fprint(p.out, "> ")
}

func (p *ChatPrinter) ensureNewline() {
	if p.inline {
		fmt.Fprint(p.out, "\n")
		p.inline = false
	}
}

func (p *ChatPrinter) Handle(ev protocol.Event) {
	p.outMu.Lock()
	defer p.outMu.Unlock()
	switch e := concreteEvent(ev).(type) {
	case protocol.LlmTokenEvent:
		fmt.Fprint(p.out, e.Token)
		p.inline = true
	case protocol.ToolCallStartedEvent:
		p.ensureNewline()
		fmt.Fprintf(p.out, "[tool] %s\n", e.ToolName)
	case protocol.PermissionRequestedEvent:
		p.ensureNewline()
		fmt.Fprintf(p.out, "[permission] %s  %s\n", e.ToolName, e.ParamPreview)
		fmt.Fprintln(p.out, permissionHint)
		p.mu.Lock()
		p.pending = e.ToolUseID
		p.mu.Unlock()
	case protocol.SessionWaitingForInputEvent:
		p.ensureNewline()
		p.mu.Lock()
		p.pending = ""
		p.mu.Unlock()
		fmt.Fprintln(p.out, "[waiting for input]")
	case protocol.SessionClosedEvent:
		p.ensureNewline()
		fmt.Fprintln(p.out, "session closed.")
	}
}

// consumePermission clears the pending id only if it still matches, avoiding a
// race with a newly arrived permission request.
func (p *ChatPrinter) consumePermission(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.pending != id {
		return false
	}
	p.pending = ""
	return true
}

func (p *ChatPrinter) PendingPermissionID() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pending
}

// cmdChat mirrors commands/chat.py:_chat_async.
func cmdChat(ctx context.Context, cfg *config.Config, in io.Reader, out, errOut io.Writer) int {
	client := transport.NewClient(addrOf(cfg))
	if err := client.Connect(ctx); err != nil {
		fmt.Fprintf(errOut, "error: core not running (%s:%d)\n", cfg.Host, cfg.Port)
		return 1
	}
	defer client.Close()

	printer := &ChatPrinter{out: out, errOut: errOut}
	client.OnEvent(printer.Handle)

	loopCtx, cancelLoop := context.WithCancel(ctx)
	loopDone := make(chan struct{})
	go func() {
		defer close(loopDone)
		_ = client.RunEventLoop(loopCtx)
	}()
	defer func() {
		cancelLoop()
		<-loopDone
	}()

	subscribeParams, _ := json.Marshal(protocol.SubscribeParams{
		Topics: []string{"session.*", "run.*", "tool.*", "llm.token", "permission.*"},
		Scope:  "global",
	})
	if _, err := client.SendCommand(ctx, protocol.MethodSubscribe, subscribeParams); err != nil {
		reportIPCError(errOut, err)
		return 1
	}
	createParams, _ := json.Marshal(protocol.SessionCreateParams{Mode: "chat"})
	createdRaw, err := client.SendCommand(ctx, protocol.MethodSessionCreate, createParams)
	if err != nil {
		reportIPCError(errOut, err)
		return 1
	}
	var created protocol.SessionCreateResult
	if err := json.Unmarshal(createdRaw, &created); err != nil {
		reportIPCError(errOut, err)
		return 1
	}
	sessionID := created.SessionID
	fmt.Fprintf(out, "[session: %s]\n", sessionID)

	lines := make(chan string)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		r := bufio.NewReader(in)
		for {
			printer.printPrompt()
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			select {
			case lines <- line:
			case <-ctx.Done():
				return
			}
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return 130
		case <-readDone:
			// stdin EOF: close the session and finish, like Python's EOFError.
			closeParams, _ := json.Marshal(protocol.SessionCloseParams{SessionID: sessionID})
			_, _ = client.SendCommand(context.Background(), protocol.MethodSessionClose, closeParams)
			return 0
		case line := <-lines:
			content := strings.TrimSpace(line)
			if content == "" {
				continue
			}
			if pending := printer.PendingPermissionID(); pending != "" {
				decision, ok := decisionMap[strings.ToLower(content)]
				if !ok {
					fmt.Fprintln(out, decisionRetryHint)
					continue
				}
				if !printer.consumePermission(pending) {
					continue
				}
				params, _ := json.Marshal(protocol.PermRespondParams{ToolUseID: pending, Decision: decision})
				if _, err := client.SendCommand(ctx, protocol.MethodPermRespond, params); err != nil {
					reportIPCError(errOut, err)
					return 1
				}
				continue
			}
			params, _ := json.Marshal(protocol.SessionSendParams{SessionID: sessionID, Content: content})
			if _, err := client.SendCommand(ctx, protocol.MethodSessionSend, params); err != nil {
				reportIPCError(errOut, err)
				return 1
			}
		}
	}
}
