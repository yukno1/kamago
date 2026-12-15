package app

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"testing"
	"time"

	"kama/internal/config"
	"kama/internal/protocol"
	"kama/internal/transport"
)

// startAppTestServer assembles the real P1 daemon graph on a free port and
// connects a real SocketClient. It returns the app (so tests can inject a
// fake event via a.bus.Publish), the client, and the event delivery channel.
// Cleanup cancels the loop, closes the socket, waits for the loop goroutine,
// and stops the daemon; no shared state is asserted outside the channel.
func startAppTestServer(t *testing.T) (*App, *transport.SocketClient, <-chan protocol.Event) {
	t.Helper()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		t.Fatal(err)
	}
	_ = l.Close()

	cfg := config.Default()
	cfg.Host = host
	cfg.Port = port
	cfg.Logging.File = ""     // stderr only; never touch ~/.kama/logs
	cfg.Trace.Enabled = false // trace writer goes to os.DevNull

	a, err := New(cfg, "test-version")
	if err != nil {
		t.Fatal(err)
	}
	if err := a.server.Start(); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	client := transport.NewClient(addr)
	if err := client.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	events := make(chan protocol.Event, 8)
	client.OnEvent(func(ev protocol.Event) { events <- ev })

	loopCtx, loopCancel := context.WithCancel(ctx)
	loopDone := make(chan error, 1)
	go func() { loopDone <- client.RunEventLoop(loopCtx) }()

	t.Cleanup(func() {
		loopCancel()
		_ = client.Close()
		<-loopDone
		_ = a.Stop()
	})
	return a, client, events
}

func subscribeRunTopics(t *testing.T, ctx context.Context, client *transport.SocketClient) {
	t.Helper()
	params, err := json.Marshal(protocol.SubscribeParams{Topics: []string{"run.*"}, Scope: "global"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SendCommand(ctx, protocol.MethodSubscribe, params); err != nil {
		t.Fatalf("event.subscribe: %v", err)
	}
}

// TestSubscribeReceivesPublishedEvent proves the "event.subscribe fake event
// broadcast is testable" claim in the P1 status row: a fake event injected via
// the bus reaches a real subscribing client through broadcaster → TCP →
// SocketClient. Production event sources stay in P2+; this only tests delivery.
func TestSubscribeReceivesPublishedEvent(t *testing.T) {
	a, client, events := startAppTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	subscribeRunTopics(t, ctx, client)

	a.bus.Publish(ctx, protocol.RunStartedEvent{
		Type: "run.started", Run: "run-e2e", Goal: "g", Ts: protocol.NowISO(),
	})

	select {
	case ev := <-events:
		if ev.EventType() != "run.started" || ev.RunID() != "run-e2e" {
			t.Fatalf("delivered event = %#v (want run.started/run-e2e)", ev)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for published event")
	}
}

// TestSubscribeFiltersUnmatchedTopic complements the broadcaster unit test at
// the end-to-end level: an event whose type misses run.* must not be pushed.
func TestSubscribeFiltersUnmatchedTopic(t *testing.T) {
	a, client, events := startAppTestServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	subscribeRunTopics(t, ctx, client)

	a.bus.Publish(ctx, protocol.CoreStartedEvent{
		Type: "core.started", ListenAddr: "127.0.0.1:0", Version: "test-version",
	})

	select {
	case ev := <-events:
		t.Fatalf("unmatched topic was pushed: %#v", ev)
	case <-time.After(300 * time.Millisecond):
	}
}
