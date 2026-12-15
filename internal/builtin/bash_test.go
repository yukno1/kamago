package builtin

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func platformCommand(windowsCmd, posixCmd string) string {
	if runtime.GOOS == "windows" {
		return windowsCmd
	}
	return posixCmd
}

func decodeForTest(t *testing.T, tool interface {
	DecodeParams(json.RawMessage) (any, error)
}, raw string) any {
	t.Helper()
	params, err := tool.DecodeParams(json.RawMessage(raw))
	if err != nil {
		t.Fatalf("DecodeParams(%s) failed: %v", raw, err)
	}
	return params
}

func TestBashToolInvoke(t *testing.T) {
	tool := NewBashTool()
	bigFile := filepath.Join(t.TempDir(), "big.txt")
	if err := os.WriteFile(bigFile, []byte(strings.Repeat("a", 70*1024)), 0644); err != nil {
		t.Fatal(err)
	}
	// Pass the path through the environment: embedding quotes in a cmd /c
	// command is mangled by Go's Windows command-line quoting.
	t.Setenv("BIGFILE", bigFile)
	bigParams, err := json.Marshal(map[string]any{
		"command": platformCommand(`type %BIGFILE%`, `cat "$BIGFILE"`),
	})
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name        string
		params      string
		wantErrType string
		wantContent string
		wantPrefix  string
		wantSuffix  string
		wantNoErr   bool
	}{
		{
			name:        "success stdout",
			params:      `{"command": "` + platformCommand("echo hello", "echo hello") + `"}`,
			wantContent: "hello",
			wantNoErr:   true,
		},
		{
			name:        "nonzero exit",
			params:      `{"command": "exit 2"}`,
			wantErrType: errorTypeRuntime,
			wantContent: "[exit 2]",
		},
		{
			name:        "timeout",
			params:      `{"command": "` + platformCommand("for /l %i in (1,1,100000000) do @rem", "sleep 5") + `", "timeout": 1}`,
			wantErrType: errorTypeTimeout,
			wantContent: "[timeout after 1s]",
		},
		{
			name:        "stderr merged",
			params:      `{"command": "` + platformCommand("echo err 1>&2", "echo err >&2") + `"}`,
			wantContent: "err",
			wantNoErr:   true,
		},
		{
			name:       "64KB truncation",
			params:     string(bigParams),
			wantNoErr:  true,
			wantPrefix: strings.Repeat("a", 64*1024),
			wantSuffix: "\n[truncated]",
		},
		{
			name:        "no output",
			params:      `{"command": "` + platformCommand("rem", "true") + `"}`,
			wantContent: "[no output]",
			wantNoErr:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			res, err := tool.Invoke(ctx, decodeForTest(t, tool, tc.params))
			if err != nil {
				t.Fatalf("unexpected go error: %v", err)
			}
			if tc.wantNoErr && res.IsError {
				t.Fatalf("unexpected error result: %+v", res)
			}
			if !tc.wantNoErr && !res.IsError {
				t.Fatalf("expected error result, got %+v", res)
			}
			if tc.wantErrType != "" && res.ErrorType != tc.wantErrType {
				t.Fatalf("ErrorType = %q, want %q", res.ErrorType, tc.wantErrType)
			}
			if tc.wantContent != "" && !strings.Contains(res.Content, tc.wantContent) {
				t.Fatalf("content %q does not contain %q", res.Content, tc.wantContent)
			}
			if tc.wantPrefix != "" && !strings.HasPrefix(res.Content, tc.wantPrefix) {
				t.Fatalf("content does not start with %d-byte prefix", len(tc.wantPrefix))
			}
			if tc.wantSuffix != "" && !strings.HasSuffix(res.Content, tc.wantSuffix) {
				t.Fatalf("content does not end with %q", tc.wantSuffix)
			}
		})
	}
}

func TestTruncateBashOutputMultibyte(t *testing.T) {
	// 40k CJK chars = 120k bytes (> 64KB). Python slices the decoded string
	// by character, so all 40k chars survive; byte slicing would keep ~21k.
	raw := []byte(strings.Repeat("界", 40*1024))
	out := truncateBashOutput(raw, maxBashOutput)
	body := strings.TrimSuffix(out, "\n[truncated]")
	if got := len([]rune(body)); got != 40*1024 {
		t.Fatalf("kept %d characters, want %d (byte-based slicing regresssion)", got, 40*1024)
	}
	if !strings.HasSuffix(out, "\n[truncated]") {
		t.Fatal("missing truncation marker")
	}
	// Under the byte limit, no marker and content is verbatim.
	small := strings.Repeat("界", 8)
	if got := truncateBashOutput([]byte(small), maxBashOutput); got != small {
		t.Fatalf("small output changed: %q", got)
	}
}

func TestBashDecodeParams(t *testing.T) {
	tool := NewBashTool()
	cases := []struct {
		name    string
		raw     string
		wantErr bool
		timeout int
	}{
		{name: "default timeout", raw: `{"command":"echo x"}`, timeout: 60},
		{name: "unknown fields ignored", raw: `{"command":"echo x","timeout":5,"extra":true}`, timeout: 5},
		{name: "missing command", raw: `{"timeout":5}`, wantErr: true},
		{name: "null command", raw: `{"command":null}`, wantErr: true},
		{name: "wrong command type", raw: `{"command":123}`, wantErr: true},
		{name: "timeout too small", raw: `{"command":"x","timeout":0}`, wantErr: true},
		{name: "timeout too large", raw: `{"command":"x","timeout":121}`, wantErr: true},
		{name: "null timeout", raw: `{"command":"x","timeout":null}`, wantErr: true},
		{name: "non-object", raw: `[]`, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tool.DecodeParams(json.RawMessage(tc.raw))
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected schema error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			p := got.(*BashParams)
			if p.Timeout != tc.timeout {
				t.Fatalf("Timeout = %d, want %d", p.Timeout, tc.timeout)
			}
		})
	}
}
