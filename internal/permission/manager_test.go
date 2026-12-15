package permission

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"kama/internal/protocol"
)

// Compile-time proof that Manager satisfies the tools.PermissionChecker
// signature: emit is the unnamed func(protocol.Event) form.
var _ interface {
	CheckAndWait(context.Context, string, string, string, string, map[string]any, func(protocol.Event)) (bool, string)
} = (*Manager)(nil)

type checkResult struct {
	allowed  bool
	decision string
	event    protocol.Event
	emits    int
}

// runCheck drives CheckAndWait and replies synchronously from inside emit,
// matching how the tools layer invokes the checker.
func runCheck(t *testing.T, m *Manager, toolUseID, sessionID, tool string, params map[string]any, reply string) checkResult {
	t.Helper()
	var result checkResult
	done := make(chan struct{})
	go func() {
		result.allowed, result.decision = m.CheckAndWait(
			context.Background(), "run-1", toolUseID, tool, sessionID, params,
			func(event protocol.Event) {
				result.emits++
				result.event = event
				if reply != "" {
					m.Respond(toolUseID, reply)
				}
			},
		)
		close(done)
	}()
	select {
	case <-done:
		return result
	case <-time.After(2 * time.Second):
		t.Fatal("CheckAndWait did not return")
		return result
	}
}

func TestManagerDenyPattern(t *testing.T) {
	policies := map[string]ToolPolicy{
		"bash": {Default: DecisionAllow, DenyPatterns: []string{`rm -rf`}},
	}
	m := NewManager(policies, "", 0)
	got := runCheck(t, m, "u1", "s1", "bash", map[string]any{"command": "rm -rf /tmp"}, "allow_once")
	if got.allowed || got.decision != "auto_deny" || got.emits != 0 {
		t.Fatalf("deny_pattern result = (%v, %q, emits=%d), want (false, auto_deny, 0)",
			got.allowed, got.decision, got.emits)
	}
	if len(m.pending) != 0 {
		t.Errorf("deny_pattern left %d pending entries", len(m.pending))
	}
}

func TestManagerOutsideCwdForcesAsk(t *testing.T) {
	policies := map[string]ToolPolicy{
		"bash": {Default: DecisionAllow, AllowPatterns: []string{".*"}},
	}
	m := NewManager(policies, "", 0)
	got := runCheck(t, m, "u2", "s1", "bash", map[string]any{"command": "cat /tmp/x"}, "allow_once")
	if !got.allowed || got.decision != "allow_once" || got.emits != 1 {
		t.Fatalf("outside result = (%v, %q, emits=%d), want (true, allow_once, 1)",
			got.allowed, got.decision, got.emits)
	}
}

func TestManagerOutsideCwdBeatsPersistentCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	if err := SavePolicyFile(map[string]string{"bash": "deny"}, path); err != nil {
		t.Fatal(err)
	}
	m := NewManager(nil, path, 0)
	got := runCheck(t, m, "u3", "s1", "bash", map[string]any{"command": "cat /tmp/x"}, "allow_once")
	if !got.allowed || got.decision != "allow_once" || got.emits != 1 {
		t.Fatalf("outside vs cache = (%v, %q, emits=%d), want (true, allow_once, 1)",
			got.allowed, got.decision, got.emits)
	}
}

func TestManagerSessionCache(t *testing.T) {
	m := NewManager(nil, "", 0)
	params := map[string]any{"command": "echo hi"}

	first := runCheck(t, m, "u4", "s1", "bash", params, "always_allow")
	if !first.allowed || first.decision != "always_allow" || first.emits != 1 {
		t.Fatalf("first result = (%v, %q, emits=%d)", first.allowed, first.decision, first.emits)
	}

	second := runCheck(t, m, "u5", "s1", "bash", params, "allow_once")
	if !second.allowed || second.decision != "auto_allow" || second.emits != 0 {
		t.Fatalf("session cache hit = (%v, %q, emits=%d), want (true, auto_allow, 0)",
			second.allowed, second.decision, second.emits)
	}

	// Session cache is keyed by (session, tool) and takes priority over the
	// persistent cache: the same tool in s1 stays allowed even when the
	// persistent entry says deny, while s2 sees the persistent deny.
	m.sessionAlways[sessionToolKey{"s1", "custom"}] = "allow"
	m.persistentAlways["custom"] = "deny"

	third := runCheck(t, m, "u6", "s1", "custom", map[string]any{}, "deny_once")
	if !third.allowed || third.decision != "auto_allow" || third.emits != 0 {
		t.Fatalf("session cache priority = (%v, %q, emits=%d), want (true, auto_allow, 0)",
			third.allowed, third.decision, third.emits)
	}

	fourth := runCheck(t, m, "u7", "s2", "custom", map[string]any{}, "allow_once")
	if fourth.allowed || fourth.decision != "auto_deny" || fourth.emits != 0 {
		t.Fatalf("other session = (%v, %q, emits=%d), want (false, auto_deny, 0)",
			fourth.allowed, fourth.decision, fourth.emits)
	}
}

func TestManagerPersistentCache(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	if err := SavePolicyFile(map[string]string{"bash": "deny"}, path); err != nil {
		t.Fatal(err)
	}
	m := NewManager(nil, path, 0)
	got := runCheck(t, m, "u7", "s1", "bash", map[string]any{"command": "echo hi"}, "allow_once")
	if got.allowed || got.decision != "auto_deny" || got.emits != 0 {
		t.Fatalf("persistent cache hit = (%v, %q, emits=%d), want (false, auto_deny, 0)",
			got.allowed, got.decision, got.emits)
	}
}

func TestManagerAllowPattern(t *testing.T) {
	policies := map[string]ToolPolicy{
		"bash": {Default: DecisionAsk, AllowPatterns: []string{`^echo `}},
	}
	m := NewManager(policies, "", 0)
	got := runCheck(t, m, "u8", "s1", "bash", map[string]any{"command": "echo hi"}, "allow_once")
	if !got.allowed || got.decision != "auto_allow" || got.emits != 0 {
		t.Fatalf("allow_pattern = (%v, %q, emits=%d), want (true, auto_allow, 0)",
			got.allowed, got.decision, got.emits)
	}
}

func TestManagerDefaultAllowAndDeny(t *testing.T) {
	tests := []struct {
		name     string
		tool     string
		default_ Decision
		wantOK   bool
		wantDec  string
	}{
		{"default allow", "read_file", DecisionAllow, true, "auto_allow"},
		{"default deny", "custom", DecisionDeny, false, "auto_deny"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewManager(map[string]ToolPolicy{tt.tool: {Default: tt.default_}}, "", 0)
			got := runCheck(t, m, "u9", "s1", tt.tool, map[string]any{"path": "/x"}, "allow_once")
			if got.allowed != tt.wantOK || got.decision != tt.wantDec || got.emits != 0 {
				t.Fatalf("result = (%v, %q, emits=%d), want (%v, %q, 0)",
					got.allowed, got.decision, got.emits, tt.wantOK, tt.wantDec)
			}
		})
	}
}

func TestManagerAllowOnceDoesNotCache(t *testing.T) {
	m := NewManager(nil, "", 0)
	params := map[string]any{"command": "echo hi"}
	first := runCheck(t, m, "u10", "s1", "bash", params, "allow_once")
	if !first.allowed || first.decision != "allow_once" {
		t.Fatalf("allow_once = (%v, %q)", first.allowed, first.decision)
	}
	second := runCheck(t, m, "u11", "s1", "bash", params, "deny_once")
	if second.allowed || second.decision != "deny_once" || second.emits != 1 {
		t.Fatalf("allow_once leaked into cache = (%v, %q, emits=%d)",
			second.allowed, second.decision, second.emits)
	}
}

func TestManagerAlwaysAllowPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "policy.toml")
	m := NewManager(nil, path, 0)
	got := runCheck(t, m, "u12", "s1", "bash", map[string]any{"command": "echo hi"}, "always_allow")
	if !got.allowed || got.decision != "always_allow" || got.emits != 1 {
		t.Fatalf("always_allow = (%v, %q, emits=%d)", got.allowed, got.decision, got.emits)
	}
	want := "# ~/.kama/policy.toml\n# 由 kama-core 自动管理，手动编辑生效但格式须正确\n\n[always]\nbash = \"allow\"\n"
	assertFileContent(t, path, want)
	if cached := m.sessionAlways[sessionToolKey{"s1", "bash"}]; cached != "allow" {
		t.Errorf("session cache = %q, want allow", cached)
	}
	if cached := m.persistentAlways["bash"]; cached != "allow" {
		t.Errorf("persistent cache = %q, want allow", cached)
	}
}

func TestManagerAlwaysDenyPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	m := NewManager(nil, path, 0)
	got := runCheck(t, m, "u13", "s1", "bash", map[string]any{"command": "echo hi"}, "always_deny")
	if got.allowed || got.decision != "always_deny" || got.emits != 1 {
		t.Fatalf("always_deny = (%v, %q, emits=%d)", got.allowed, got.decision, got.emits)
	}
	want := "# ~/.kama/policy.toml\n# 由 kama-core 自动管理，手动编辑生效但格式须正确\n\n[always]\nbash = \"deny\"\n"
	assertFileContent(t, path, want)
	second := runCheck(t, m, "u14", "s1", "bash", map[string]any{"command": "echo hi"}, "allow_once")
	if second.allowed || second.decision != "auto_deny" || second.emits != 0 {
		t.Fatalf("always_deny cache = (%v, %q, emits=%d)", second.allowed, second.decision, second.emits)
	}
}

func TestManagerDenyOnceAndUnknownDecision(t *testing.T) {
	for _, decision := range []string{"deny_once", "something_else"} {
		t.Run(decision, func(t *testing.T) {
			m := NewManager(nil, "", 0)
			first := runCheck(t, m, "u15", "s1", "bash", map[string]any{"command": "echo hi"}, decision)
			if first.allowed || first.decision != decision || first.emits != 1 {
				t.Fatalf("first = (%v, %q, emits=%d)", first.allowed, first.decision, first.emits)
			}
			second := runCheck(t, m, "u16", "s1", "bash", map[string]any{"command": "echo hi"}, "allow_once")
			if !second.allowed || second.decision != "allow_once" || second.emits != 1 {
				t.Fatalf("decision cached unexpectedly = (%v, %q, emits=%d)",
					second.allowed, second.decision, second.emits)
			}
		})
	}
}

func TestManagerTimeoutAndPendingCleanup(t *testing.T) {
	m := NewManager(nil, "", 50*time.Millisecond)
	got := runCheck(t, m, "u17", "s1", "bash", map[string]any{"command": "echo hi"}, "")
	if got.allowed || got.decision != "timeout" || got.emits != 1 {
		t.Fatalf("timeout = (%v, %q, emits=%d), want (false, timeout, 1)",
			got.allowed, got.decision, got.emits)
	}
	if len(m.pending) != 0 {
		t.Errorf("timeout left %d pending entries", len(m.pending))
	}
	// A late reply for a removed ID must be silently ignored.
	m.Respond("u17", "allow_once")
	if len(m.pending) != 0 {
		t.Error("late Respond changed pending state")
	}
}

func TestManagerNoTimeoutWaitsForReply(t *testing.T) {
	m := NewManager(nil, "", 0)
	var result checkResult
	done := make(chan struct{})
	go func() {
		result.allowed, result.decision = m.CheckAndWait(
			context.Background(), "run-1", "u18", "bash", "s1",
			map[string]any{"command": "echo hi"},
			func(event protocol.Event) {
				time.AfterFunc(30*time.Millisecond, func() { m.Respond("u18", "allow_once") })
			},
		)
		close(done)
	}()
	select {
	case <-done:
		if !result.allowed || result.decision != "allow_once" {
			t.Fatalf("result = (%v, %q), want (true, allow_once)", result.allowed, result.decision)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout=0 must wait indefinitely for a reply")
	}
}

func TestManagerRespondUnknownID(t *testing.T) {
	m := NewManager(nil, "", 0)
	m.Respond("does-not-exist", "allow_once")
	if len(m.pending) != 0 {
		t.Fatal("Respond on unknown ID mutated pending")
	}
	got := runCheck(t, m, "u19", "s1", "bash", map[string]any{"command": "echo hi"}, "allow_once")
	if !got.allowed || got.decision != "allow_once" {
		t.Fatalf("manager unusable after unknown Respond: (%v, %q)", got.allowed, got.decision)
	}
}

func TestManagerCancelSession(t *testing.T) {
	m := NewManager(nil, "", 0)
	emitted := make(chan struct{})
	var result checkResult
	done := make(chan struct{})
	go func() {
		result.allowed, result.decision = m.CheckAndWait(
			context.Background(), "run-1", "u20", "bash", "s1",
			map[string]any{"command": "echo hi"},
			func(event protocol.Event) { close(emitted) },
		)
		close(done)
	}()
	select {
	case <-emitted:
	case <-time.After(2 * time.Second):
		t.Fatal("permission.requested was not emitted")
	}
	m.CancelSession("s1")
	select {
	case <-done:
		if result.allowed || result.decision != "deny_once" {
			t.Fatalf("cancel result = (%v, %q), want (false, deny_once)", result.allowed, result.decision)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("CancelSession did not unblock the waiter")
	}
	if len(m.pending) != 0 {
		t.Errorf("CancelSession left %d pending entries", len(m.pending))
	}
}

func TestManagerEmittedEventFields(t *testing.T) {
	m := NewManager(nil, "", 0)
	params := map[string]any{"command": "echo hi"}
	got := runCheck(t, m, "u21", "sess-9", "bash", params, "allow_once")
	if got.event == nil {
		t.Fatal("no permission.requested event emitted")
	}
	if got.event.EventType() != "permission.requested" || got.event.RunID() != "run-1" {
		t.Errorf("event header = (%q, %q), want (permission.requested, run-1)",
			got.event.EventType(), got.event.RunID())
	}
	requested, ok := got.event.(protocol.PermissionRequestedEvent)
	if !ok {
		t.Fatalf("event type = %T, want protocol.PermissionRequestedEvent", got.event)
	}
	if requested.ToolUseID != "u21" || requested.ToolName != "bash" || requested.SessionID != "sess-9" {
		t.Errorf("event ids = (%q, %q, %q)", requested.ToolUseID, requested.ToolName, requested.SessionID)
	}
	if requested.ParamPreview != "command='echo hi'" {
		t.Errorf("ParamPreview = %q", requested.ParamPreview)
	}
	if requested.Ts == "" {
		t.Error("Ts is empty")
	}
	var decoded map[string]any
	if err := json.Unmarshal(requested.Params, &decoded); err != nil {
		t.Fatalf("Params is not valid JSON: %v", err)
	}
	if decoded["command"] != "echo hi" {
		t.Errorf("decoded Params = %v", decoded)
	}
}

func TestManagerEvaluateUsesPolicies(t *testing.T) {
	m := NewManager(map[string]ToolPolicy{
		"bash": {Default: DecisionDeny},
	}, "", 0)
	if got := m.Evaluate("bash", map[string]any{"command": "echo hi"}); got != DecisionDeny {
		t.Errorf("Evaluate(bash) = %q, want deny", got)
	}
	if got := m.Evaluate("unknown", nil); got != DecisionAsk {
		t.Errorf("Evaluate(unknown) = %q, want ask", got)
	}
}

func TestConcurrentAlwaysApprovalsDoNotLoseEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.toml")
	m := NewManager(nil, path, 0)

	const n = 8
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			tool := "tool" + string(rune('a'+i))
			if !m.applyResponse("always_allow", "sess", tool) {
				t.Errorf("always_allow should grant for %s", tool)
			}
		}(i)
	}
	wg.Wait()

	got := LoadPolicyFile(path)
	if len(got) != n {
		t.Fatalf("persisted %d entries after %d concurrent always_allow, want %d: %v", len(got), n, n, got)
	}
	for i := 0; i < n; i++ {
		tool := "tool" + string(rune('a'+i))
		if got[tool] != "allow" {
			t.Errorf("entry %s = %q, want allow", tool, got[tool])
		}
	}
}

func assertFileContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Errorf("file content = %q, want %q", string(data), want)
	}
}
