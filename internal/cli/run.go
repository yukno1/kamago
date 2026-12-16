package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"kama/internal/config"
	"kama/internal/protocol"
	"kama/internal/transport"
)

func addrOf(cfg *config.Config) string {
	return fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
}

// cmdRun mirrors commands/run.py:_run_async: subscribe, trigger agent.run,
// stream events until run.finished, and map a non-success status to exit 1.
func cmdRun(ctx context.Context, cfg *config.Config, goal string, out, errOut io.Writer) int {
	client := transport.NewClient(addrOf(cfg))
	if err := client.Connect(ctx); err != nil {
		fmt.Fprintf(errOut, "error: core not running (%s:%d)\n", cfg.Host, cfg.Port)
		return 1
	}
	defer client.Close()

	printer := newStdoutPrinter(out, errOut)
	finished := make(chan struct{})
	var once sync.Once
	var exitCode int

	unsub := client.OnEvent(func(ev protocol.Event) {
		printer.Handle(ev)
		if ev.EventType() == "run.finished" {
			if status, _ := ev.AsMap()["status"].(string); status != "success" {
				exitCode = 1
			}
			once.Do(func() { close(finished) })
		}
	})
	defer unsub()

	loopCtx, cancelLoop := context.WithCancel(ctx)
	loopDone := make(chan struct{})
	var loopErr error
	go func() {
		defer close(loopDone)
		loopErr = client.RunEventLoop(loopCtx)
	}()
	defer func() {
		cancelLoop()
		<-loopDone
	}()

	subscribeParams, _ := json.Marshal(protocol.SubscribeParams{
		Topics: []string{"run.*", "step.*", "tool.*", "llm.token", "llm.usage"},
		Scope:  "global",
	})
	if _, err := client.SendCommand(ctx, protocol.MethodSubscribe, subscribeParams); err != nil {
		reportIPCError(errOut, err)
		return 1
	}
	runParams, _ := json.Marshal(protocol.AgentRunParams{Goal: goal})
	if _, err := client.SendCommand(ctx, protocol.MethodAgentRun, runParams); err != nil {
		reportIPCError(errOut, err)
		return 1
	}

	select {
	case <-finished:
		return exitCode
	case <-ctx.Done():
		return 130
	case <-loopDone:
		if loopErr == nil || errors.Is(loopErr, context.Canceled) {
			return 1
		}
		reportIPCError(errOut, loopErr)
		return 1
	}
}

func reportIPCError(errOut io.Writer, err error) {
	fmt.Fprintf(errOut, "error: %s\n", err)
}
