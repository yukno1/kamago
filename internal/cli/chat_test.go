package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestChatPrinter(t *testing.T) {
	var out, errOut bytes.Buffer
	p := &ChatPrinter{out: &out, errOut: &errOut}

	p.Handle(rawEvent(t, `{"type":"llm.token","run_id":"r","token":"hello","ts":"t"}`))
	if !p.inline {
		t.Fatal("inline flag not set by token")
	}
	p.Handle(rawEvent(t, `{"type":"permission.requested","run_id":"r","tool_use_id":"u1","tool_name":"bash","params":{"command":"ls"},"param_preview":"command='ls'","session_id":"s","ts":"t"}`))
	if got := p.PendingPermissionID(); got != "u1" {
		t.Fatalf("pending = %q", got)
	}
	if !p.consumePermission("u1") || p.PendingPermissionID() != "" {
		t.Fatal("permission was not consumed")
	}
	if p.consumePermission("u1") {
		t.Fatal("stale permission should not consume")
	}
	p.Handle(rawEvent(t, `{"type":"session.waiting_for_input","session_id":"s","last_run_id":"r","ts":"t"}`))

	got := out.String()
	for _, want := range []string{
		"hello\n",
		"[permission] bash  command='ls'\n",
		permissionHint + "\n",
		"[waiting for input]\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("stdout missing %q in %q", want, got)
		}
	}
}

func TestDecisionMap(t *testing.T) {
	for in, want := range map[string]string{
		"y": "allow_once", "a": "always_allow", "n": "deny_once", "d": "always_deny",
	} {
		if got := decisionMap[in]; got != want {
			t.Errorf("decisionMap[%q] = %q, want %q", in, got, want)
		}
	}
	if _, ok := decisionMap["x"]; ok {
		t.Fatal("unexpected decision for x")
	}
}
