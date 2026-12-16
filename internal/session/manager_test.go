package session

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"kama/internal/agent"
	"kama/internal/builtin"
	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
	"kama/internal/task"
)

type fakeRunner struct {
	mu       sync.Mutex
	outcome  agent.RunOutcome
	started  chan struct{}
	release  chan struct{}
	requests []agent.RunInput
}

func (f *fakeRunner) Run(_ context.Context, in agent.RunInput) (agent.RunOutcome, error) {
	f.mu.Lock()
	f.requests = append(f.requests, in)
	f.mu.Unlock()
	if f.started != nil {
		close(f.started)
		<-f.release
	}
	return f.outcome, nil
}

func assistantMessage(text string) llm.Message {
	raw, _ := json.Marshal(text)
	return llm.Message{Role: "assistant", Content: raw}
}

func newTestManager(t *testing.T, runner Runner, provider func() (llm.Provider, error)) (*Manager, *Store, *eventbus.Bus) {
	t.Helper()
	store, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	bus := eventbus.New(nil)
	m := NewManager(Deps{
		Store: store, Runner: runner, Bus: bus, ProviderFactory: provider,
		TaskStoreFactory: func(dir string) (builtin.TaskStore, error) { return task.NewManager(dir) },
	})
	return m, store, bus
}

func handlerCode(t *testing.T, err error) int {
	t.Helper()
	var he *protocol.HandlerError
	if !errors.As(err, &he) {
		t.Fatalf("error %v is not HandlerError", err)
	}
	return he.Code
}

type fakeSkillResolver struct {
	skill *ResolvedSkill
	name  string
}

func (f *fakeSkillResolver) Resolve(name string) *ResolvedSkill {
	f.name = name
	return f.skill
}

func TestSkillSlashCommandResolution(t *testing.T) {
	runner := &fakeRunner{}
	store, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	bus := eventbus.New(nil)
	resolver := &fakeSkillResolver{skill: &ResolvedSkill{
		Template:     "do $ARGUMENTS carefully",
		AllowedTools: []string{"read_file"},
	}}
	m := NewManager(Deps{
		Store: store, Runner: runner, Bus: bus,
		TaskStoreFactory: func(dir string) (builtin.TaskStore, error) { return task.NewManager(dir) },
		SkillResolver:    resolver,
	})
	var invoked []protocol.SkillInvokedEvent
	bus.Subscribe(func(ev protocol.Event) {
		if e, ok := ev.(protocol.SkillInvokedEvent); ok {
			invoked = append(invoked, e)
		}
	})
	sess, err := m.Create(ModeChat, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.SendMessage(context.Background(), sess.ID, "/review the diff", "run-1"); err != nil {
		t.Fatal(err)
	}
	if resolver.name != "review" {
		t.Fatalf("resolved skill name = %q", resolver.name)
	}
	if len(invoked) != 1 || invoked[0].SkillName != "review" || invoked[0].Arguments != "the diff" || invoked[0].Run != "run-1" {
		t.Fatalf("skill.invoked events = %+v", invoked)
	}
	in := runner.requests[0]
	if in.Goal != "do the diff carefully" || in.SystemOverride != "do $ARGUMENTS carefully" {
		t.Fatalf("run input goal/override = %q / %q", in.Goal, in.SystemOverride)
	}
	if len(in.Whitelist) != 1 || in.Whitelist[0] != "read_file" {
		t.Fatalf("whitelist = %v", in.Whitelist)
	}
	// The raw "/cmd" is archived verbatim in history (manager.py:82).
	msgs, err := store.ReadMessages(sess.ID)
	if err != nil || len(msgs) == 0 {
		t.Fatalf("history = %v err=%v", msgs, err)
	}
	if got := string(msgs[0].Content); !strings.Contains(got, "/review the diff") {
		t.Fatalf("archived message = %s", got)
	}

	// Unknown slash command: no event, goal stays verbatim.
	resolver.skill = nil
	runner.requests = nil
	if _, err := m.SendMessage(context.Background(), sess.ID, "/unknown foo", "run-2"); err != nil {
		t.Fatal(err)
	}
	if len(invoked) != 1 || len(runner.requests) != 1 {
		t.Fatalf("unknown slash produced extra events/runs: %d %d", len(invoked), len(runner.requests))
	}
	if runner.requests[0].Goal != "/unknown foo" {
		t.Fatalf("unknown slash goal = %q", runner.requests[0].Goal)
	}
}

func TestCreateAndHistory(t *testing.T) {
	runner := &fakeRunner{}
	m, store, bus := newTestManager(t, runner, nil)
	events := []string{}
	bus.Subscribe(func(ev protocol.Event) { events = append(events, ev.EventType()) })

	sess, err := m.Create(ModeChat, "title")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(sess.ID, "sess-") || len(sess.ID) != 17 {
		t.Fatalf("session id = %q", sess.ID)
	}
	if _, err := store.ReadMeta(sess.ID); err != nil {
		t.Fatalf("meta not written: %v", err)
	}
	if len(events) != 1 || events[0] != "session.created" {
		t.Fatalf("events = %v", events)
	}
	msgs, err := m.History(sess.ID)
	if err != nil || len(msgs) != 0 {
		t.Fatalf("history = %v err=%v", msgs, err)
	}
	if _, err := m.History("sess-unknown"); handlerCode(t, err) != protocol.SessionNotFound {
		t.Fatalf("unknown session error = %v", err)
	}
}

func TestSendMessagePersistsRunAndSetsWaiting(t *testing.T) {
	runner := &fakeRunner{outcome: agent.RunOutcome{
		Status: "success", Result: "done", NewMessages: []llm.Message{assistantMessage("done")},
	}}
	m, store, bus := newTestManager(t, runner, nil)
	events := []string{}
	bus.Subscribe(func(ev protocol.Event) { events = append(events, ev.EventType()) })
	sess, _ := m.Create(ModeChat, "")

	runID, err := m.SendMessage(context.Background(), sess.ID, "hello", "run-fixed")
	if err != nil {
		t.Fatal(err)
	}
	if runID != "run-fixed" {
		t.Fatalf("run id = %q", runID)
	}
	msgs, err := store.ReadMessages(sess.ID)
	if err != nil || len(msgs) != 2 {
		t.Fatalf("thread = %v err=%v", msgs, err)
	}
	if string(msgs[1].Content) != `"done"` {
		t.Fatalf("assistant message = %s", msgs[1].Content)
	}
	meta, _ := store.ReadMeta(sess.ID)
	if meta.Status != StatusWaitingForInput || meta.Title != "hello" || len(meta.RunIDs) != 1 {
		t.Fatalf("meta = %+v", meta)
	}
	if len(events) != 3 || events[1] != "session.message_received" || events[2] != "session.waiting_for_input" {
		t.Fatalf("events = %v", events)
	}
	if len(runner.requests) != 1 || runner.requests[0].Goal != "hello" || runner.requests[0].SessionID != sess.ID {
		t.Fatalf("runner input = %+v", runner.requests[0])
	}
	if runner.requests[0].TaskStoreFactory == nil || runner.requests[0].NoteSink == nil {
		t.Fatal("P4 must inject task store factory and note sink")
	}
}

func TestSendMessageOneShotClosesAndClosedRejects(t *testing.T) {
	runner := &fakeRunner{outcome: agent.RunOutcome{Status: "success"}}
	m, store, _ := newTestManager(t, runner, nil)
	sess, _ := m.Create(ModeOneShot, "")
	if _, err := m.SendMessage(context.Background(), sess.ID, "go", ""); err != nil {
		t.Fatal(err)
	}
	meta, _ := store.ReadMeta(sess.ID)
	if meta.Status != StatusClosed {
		t.Fatalf("status = %q", meta.Status)
	}
	if _, err := m.SendMessage(context.Background(), sess.ID, "again", ""); handlerCode(t, err) != protocol.SessionClosed {
		t.Fatalf("closed send error = %v", err)
	}
}

func TestSendMessageBusyIsRejected(t *testing.T) {
	runner := &fakeRunner{
		started: make(chan struct{}), release: make(chan struct{}),
		outcome: agent.RunOutcome{Status: "success"},
	}
	m, _, _ := newTestManager(t, runner, nil)
	sess, _ := m.Create(ModeChat, "")
	done := make(chan error, 1)
	go func() {
		_, err := m.SendMessage(context.Background(), sess.ID, "first", "")
		done <- err
	}()
	<-runner.started
	if _, err := m.SendMessage(context.Background(), sess.ID, "second", ""); handlerCode(t, err) != protocol.SessionBusy {
		t.Fatalf("busy error = %v", err)
	}
	close(runner.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestCompactErrorCodesAndSuccess(t *testing.T) {
	runner := &fakeRunner{}
	m, store, _ := newTestManager(t, runner, nil)
	sess, _ := m.Create(ModeChat, "")
	if _, err := m.Compact(context.Background(), sess.ID, ""); handlerCode(t, err) != protocol.CompactNoProvider {
		t.Fatalf("no-provider error = %v", err)
	}

	// A factory error is the same "no provider" condition -> -32020.
	m.deps.ProviderFactory = func() (llm.Provider, error) { return nil, errors.New("no key") }
	if _, err := m.Compact(context.Background(), sess.ID, ""); handlerCode(t, err) != protocol.CompactNoProvider {
		t.Fatalf("provider factory error = %v", err)
	}

	// A provider whose Chat fails makes CompactMessages return nil -> -32021.
	m.deps.ProviderFactory = func() (llm.Provider, error) {
		return &compactFakeProvider{err: errors.New("boom")}, nil
	}
	if _, err := m.Compact(context.Background(), sess.ID, ""); handlerCode(t, err) != protocol.CompactFailed {
		t.Fatalf("provider chat failure = %v", err)
	}

	provider := &compactFakeProvider{text: "summary"}
	m.deps.ProviderFactory = func() (llm.Provider, error) { return provider, nil }
	if err := store.AppendMessage(sess.ID, "user", json.RawMessage(`"old"`), "r1"); err != nil {
		t.Fatal(err)
	}
	result, err := m.Compact(context.Background(), sess.ID, "focus")
	if err != nil {
		t.Fatal(err)
	}
	if result.SummaryTokens <= 0 {
		t.Fatalf("result = %+v", result)
	}
	msgs, _ := store.ReadMessages(sess.ID)
	if len(msgs) != 2 || string(msgs[0].Content) == `"old"` {
		t.Fatalf("history not compacted: %+v", msgs)
	}
}

type compactFakeProvider struct {
	text string
	err  error
}

func (p *compactFakeProvider) Chat(_ context.Context, _ llm.ChatRequest) (*llm.Response, error) {
	if p.err != nil {
		return nil, p.err
	}
	return &llm.Response{Text: p.text, Usage: llm.UsageStats{OutputTokens: 4}}, nil
}

func TestNoRehydrationAfterRestart(t *testing.T) {
	runner := &fakeRunner{}
	m1, store, _ := newTestManager(t, runner, nil)
	sess, _ := m1.Create(ModeChat, "")
	m2 := NewManager(Deps{Store: store, Runner: runner, Bus: eventbus.New(nil)})
	if _, err := m2.History(sess.ID); handlerCode(t, err) != protocol.SessionNotFound {
		t.Fatalf("restart lookup error = %v", err)
	}
}

func TestSkillSlashLeadingWhitespaceArguments(t *testing.T) {
	runner := &fakeRunner{}
	store, err := NewStore(filepath.Join(t.TempDir(), "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	resolver := &fakeSkillResolver{skill: &ResolvedSkill{Template: "do $ARGUMENTS carefully"}}
	m := NewManager(Deps{
		Store: store, Runner: runner, Bus: eventbus.New(nil),
		TaskStoreFactory: func(dir string) (builtin.TaskStore, error) { return task.NewManager(dir) },
		SkillResolver:    resolver,
	})
	sess, err := m.Create(ModeChat, "")
	if err != nil {
		t.Fatal(err)
	}
	// Python: content[1:].split(None,1) strips the leading whitespace run.
	if _, err := m.SendMessage(context.Background(), sess.ID, "/  review fix bug", "run-ws"); err != nil {
		t.Fatal(err)
	}
	if resolver.name != "review" {
		t.Fatalf("skill name = %q, want review", resolver.name)
	}
	if runner.requests[0].Goal != "do fix bug carefully" {
		t.Fatalf("goal = %q, want 'do fix bug carefully'", runner.requests[0].Goal)
	}
}
