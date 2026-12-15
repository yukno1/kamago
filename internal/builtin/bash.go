package builtin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"

	"kama/internal/tools"
)

const (
	maxBashOutput      = 64 * 1024
	defaultBashTimeout = 60
)

// BashParams is the decoded parameter model for the bash tool.
type BashParams struct {
	Command string `json:"command"`
	Timeout int    `json:"timeout"`
}

// BashTool executes a shell command with combined stdout/stderr.
type BashTool struct{}

func NewBashTool() *BashTool { return &BashTool{} }

func (t *BashTool) Name() string { return "bash" }

func (t *BashTool) Description() string {
	return "Execute a shell command and return its output (stdout + stderr combined). " +
		"Non-interactive only — commands requiring user input will hang and time out. " +
		"Prefer short, focused commands. Output is truncated at 64 KB."
}

const bashSchema = `{
  "type": "object",
  "properties": {
    "command": {"type": "string", "description": "Shell command to execute."},
    "timeout": {"type": "integer", "description": "Maximum seconds to wait (default 60, max 120)."}
  },
  "required": ["command"]
}`

func (t *BashTool) InputSchema() json.RawMessage { return json.RawMessage(bashSchema) }

func (t *BashTool) DecodeParams(raw json.RawMessage) (any, error) {
	obj, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	if err := requireFields(obj, "command"); err != nil {
		return nil, err
	}
	if err := rejectNull(obj, "timeout"); err != nil {
		return nil, err
	}
	p := &BashParams{Timeout: defaultBashTimeout}
	if err := json.Unmarshal(raw, p); err != nil {
		return nil, fmt.Errorf("invalid bash params: %w", err)
	}
	if p.Timeout < 1 || p.Timeout > 120 {
		return nil, fmt.Errorf("timeout must be between 1 and 120")
	}
	return p, nil
}

func (t *BashTool) Invoke(ctx context.Context, params any) (tools.Result, error) {
	p, ok := params.(*BashParams)
	if !ok {
		return tools.Result{}, fmt.Errorf("bash: invalid params type %T", params)
	}

	shell, args := shellCommand(p.Command)
	// The inherited cwd is intentional: the Python tool never passes cwd.
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(p.Timeout)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, shell, args...)
	output, err := cmd.CombinedOutput()

	if runCtx.Err() != nil {
		return tools.Result{
			Content:   fmt.Sprintf("[timeout after %ds]", p.Timeout),
			IsError:   true,
			ErrorType: errorTypeTimeout,
		}, nil
	}
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return runtimeErrorf("[exit %d]\n%s", exitErr.ExitCode(), truncateBashOutput(output, maxBashOutput)), nil
		}
		return runtimeError(err.Error()), nil
	}

	out := truncateBashOutput(output, maxBashOutput)
	if out == "" {
		return tools.Result{Content: "[no output]"}, nil
	}
	return tools.Result{Content: out}, nil
}

func shellCommand(command string) (string, []string) {
	if runtime.GOOS == "windows" {
		shell := os.Getenv("ComSpec")
		if shell == "" {
			shell = "cmd.exe"
		}
		return shell, []string{"/c", command}
	}
	return "/bin/sh", []string{"-c", command}
}
