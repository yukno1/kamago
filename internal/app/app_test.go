package app

import (
	"context"
	"encoding/json"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"kama/internal/config"
	"kama/internal/llm"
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

	// Redirect ~/.kama (sessions + policy) into a temp dir: tests must never
	// read or write the user's real daemon data directory.
	a, err := New(cfg, "test-version", WithDataDir(t.TempDir()))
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

// TestSkillSlashCommandEndToEnd drives the real RPC path: session.send_message
// with a leading "/skill" must emit skill.invoked over the event subscription.
// The rendered goal, system override and tool whitelist are asserted at the
// session layer (manager_test.go); this test verifies the RPC/event wiring.
func TestSkillSlashCommandEndToEnd(t *testing.T) {
	a, client, events := startAppTestServer(t)
	a.providerFactory = func() (llm.Provider, error) { return &appFakeProvider{}, nil }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	params, _ := json.Marshal(protocol.SubscribeParams{Topics: []string{"skill.*"}, Scope: "global"})
	if _, err := client.SendCommand(ctx, protocol.MethodSubscribe, params); err != nil {
		t.Fatalf("subscribe: %v", err)
	}

	params, _ = json.Marshal(protocol.SessionCreateParams{Mode: "chat", Title: ""})
	raw, err := client.SendCommand(ctx, protocol.MethodSessionCreate, params)
	if err != nil {
		t.Fatal(err)
	}
	var created protocol.SessionCreateResult
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatal(err)
	}

	params, _ = json.Marshal(protocol.SessionSendParams{SessionID: created.SessionID, Content: "/review the diff"})
	if _, err := client.SendCommand(ctx, protocol.MethodSessionSend, params); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-events:
		m := ev.AsMap()
		if ev.EventType() != "skill.invoked" || m["skill_name"] != "review" || m["arguments"] != "the diff" {
			t.Fatalf("skill event = %#v (%v)", ev, m)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for skill.invoked")
	}
}

type appFakeProvider struct{}

func (p *appFakeProvider) Chat(_ context.Context, _ llm.ChatRequest) (*llm.Response, error) {
	return &llm.Response{StopReason: "end_turn", Text: "final answer"}, nil
}

// TestSessionRPCRoundTrip drives the full P4 handler set through a real
// SocketClient: create -> send_message -> get_history -> compact -> close,
// plus permission.respond's ok=true contract.
func TestSessionRPCRoundTrip(t *testing.T) {
	a, client, _ := startAppTestServer(t)
	a.providerFactory = func() (llm.Provider, error) { return &appFakeProvider{}, nil }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	params, _ := json.Marshal(protocol.SessionCreateParams{Mode: "chat", Title: "e2e"})
	raw, err := client.SendCommand(ctx, protocol.MethodSessionCreate, params)
	if err != nil {
		t.Fatal(err)
	}
	var created protocol.SessionCreateResult
	if err := json.Unmarshal(raw, &created); err != nil {
		t.Fatal(err)
	}
	if created.Status != "active" || !strings.HasPrefix(created.SessionID, "sess-") {
		t.Fatalf("create result = %+v", created)
	}

	params, _ = json.Marshal(protocol.SessionSendParams{SessionID: created.SessionID, Content: "hello"})
	raw, err = client.SendCommand(ctx, protocol.MethodSessionSend, params)
	if err != nil {
		t.Fatal(err)
	}
	var sent protocol.SessionSendResult
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatal(err)
	}
	if sent.RunID == "" {
		t.Fatal("send_message returned no run_id")
	}

	params, _ = json.Marshal(protocol.SessionHistoryParams{SessionID: created.SessionID})
	raw, err = client.SendCommand(ctx, protocol.MethodSessionHistory, params)
	if err != nil {
		t.Fatal(err)
	}
	var history protocol.SessionHistoryResult
	if err := json.Unmarshal(raw, &history); err != nil {
		t.Fatal(err)
	}
	if len(history.Messages) != 2 || history.Messages[0]["role"] != "user" {
		t.Fatalf("history = %+v", history.Messages)
	}

	params, _ = json.Marshal(protocol.SessionCompactParams{SessionID: created.SessionID, Focus: ""})
	if _, err := client.SendCommand(ctx, protocol.MethodSessionCompact, params); err != nil {
		t.Fatalf("compact: %v", err)
	}

	params, _ = json.Marshal(protocol.SessionCloseParams{SessionID: created.SessionID})
	raw, err = client.SendCommand(ctx, protocol.MethodSessionClose, params)
	if err != nil {
		t.Fatal(err)
	}
	var closed protocol.SessionCloseResult
	if err := json.Unmarshal(raw, &closed); err != nil {
		t.Fatal(err)
	}
	if closed.Status != "closed" {
		t.Fatalf("close result = %+v", closed)
	}

	params, _ = json.Marshal(protocol.PermRespondParams{ToolUseID: "unknown", Decision: "allow_once"})
	raw, err = client.SendCommand(ctx, protocol.MethodPermRespond, params)
	if err != nil {
		t.Fatal(err)
	}
	var responded protocol.PermRespondResult
	if err := json.Unmarshal(raw, &responded); err != nil || !responded.OK {
		t.Fatalf("permission.respond = %+v err=%v", responded, err)
	}
}
