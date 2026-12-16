package protocol

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"time"
)

// eventBase supplies the three Event methods to every concrete event.
// Field order here (type, then run_id when present) mirrors pydantic's
// declaration order in core/bus/events.py.
type eventBase struct {
	Type string `json:"type"`
	Run  string `json:"run_id,omitempty"`
}

func (b eventBase) EventType() string { return b.Type }
func (b eventBase) RunID() string     { return b.Run }

// NowISO matches Python datetime.now(UTC).isoformat(): microseconds with a
// +00:00 suffix, never the RFC3339 "Z" form.
func NowISO() string {
	return time.Now().UTC().Format("2006-01-02T15:04:05.000000-07:00")
}

// NewRunID returns the single canonical "YYYYMMDD-HHMMSS-<6 hex>" form from
// core/runs.py, shared by agent runs and child subagent runs.
func NewRunID() string {
	raw := make([]byte, 4)
	if _, err := rand.Read(raw); err != nil {
		return time.Now().UTC().Format("20060102-150405") + "-000000"
	}
	return time.Now().UTC().Format("20060102-150405") + "-" + hex.EncodeToString(raw)[:6]
}

// --- 24 concrete events (core/bus/events.py) ---

type CoreStartedEvent struct {
	eventBase
	ListenAddr string `json:"listen_addr"`
	Version    string `json:"version"`
}

type RunStartedEvent struct {
	eventBase
	Goal string `json:"goal"`
	Ts   string `json:"ts"`
}

type RunFinishedEvent struct {
	eventBase
	Status string  `json:"status"`
	Reason *string `json:"reason"`
	Steps  int     `json:"steps"`
	Ts     string  `json:"ts"`
}

type StepStartedEvent struct {
	eventBase
	Step int    `json:"step"`
	Ts   string `json:"ts"`
}

type StepFinishedEvent struct {
	eventBase
	Step int    `json:"step"`
	Ts   string `json:"ts"`
}

type ToolCallStartedEvent struct {
	eventBase
	ToolUseID string          `json:"tool_use_id"`
	ToolName  string          `json:"tool_name"`
	Params    json.RawMessage `json:"params"`
	Ts        string          `json:"ts"`
}

type ToolCallFinishedEvent struct {
	eventBase
	ToolUseID string `json:"tool_use_id"`
	ToolName  string `json:"tool_name"`
	ElapsedMS int    `json:"elapsed_ms"`
	Output    string `json:"output"`
	Ts        string `json:"ts"`
}

type ToolCallFailedEvent struct {
	eventBase
	ToolUseID    string `json:"tool_use_id"`
	ToolName     string `json:"tool_name"`
	ErrorClass   string `json:"error_class"`
	ErrorMessage string `json:"error_message"`
	ElapsedMS    int    `json:"elapsed_ms"`
	Attempt      int    `json:"attempt"`
	Ts           string `json:"ts"`
}

type LlmTokenEvent struct {
	eventBase
	Token string `json:"token"`
	Ts    string `json:"ts"`
}

type LlmUsageEvent struct {
	eventBase
	InputTokens              int     `json:"input_tokens"`
	OutputTokens             int     `json:"output_tokens"`
	CacheReadInputTokens     int     `json:"cache_read_input_tokens"`
	CacheCreationInputTokens int     `json:"cache_creation_input_tokens"`
	ContextPct               float64 `json:"context_pct"`
	Ts                       string  `json:"ts"`
}

type LlmModelSelectedEvent struct {
	eventBase
	Model    string `json:"model"`
	Strategy string `json:"strategy"`
	Ts       string `json:"ts"`
}

type LogLineEvent struct {
	eventBase
	Level   string `json:"level"`
	Source  string `json:"source"`
	Message string `json:"message"`
	Ts      string `json:"ts"`
}

type SessionCreatedEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
	Mode      string `json:"mode"`
	Ts        string `json:"ts"`
}

type SessionMessageReceivedEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
	Content   string `json:"content"`
	Ts        string `json:"ts"`
}

type SessionWaitingForInputEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
	LastRunID string `json:"last_run_id"`
	Ts        string `json:"ts"`
}

type SessionResumedEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
	Ts        string `json:"ts"`
}

type SessionClosedEvent struct {
	Type      string `json:"type"`
	SessionID string `json:"session_id"`
	Ts        string `json:"ts"`
}

type ContextCompactedEvent struct {
	Type           string `json:"type"`
	SessionID      string `json:"session_id"`
	Run            string `json:"run_id"`
	OriginalTokens int    `json:"original_tokens"`
	SummaryTokens  int    `json:"summary_tokens"`
	Ts             string `json:"ts"`
}

type PermissionRequestedEvent struct {
	eventBase
	ToolUseID    string          `json:"tool_use_id"`
	ToolName     string          `json:"tool_name"`
	Params       json.RawMessage `json:"params"`
	ParamPreview string          `json:"param_preview"`
	SessionID    string          `json:"session_id"`
	Ts           string          `json:"ts"`
}

type PermissionGrantedEvent struct {
	eventBase
	ToolUseID string `json:"tool_use_id"`
	Decision  string `json:"decision"`
	Ts        string `json:"ts"`
}

type PermissionDeniedEvent struct {
	eventBase
	ToolUseID string `json:"tool_use_id"`
	Decision  string `json:"decision"`
	Ts        string `json:"ts"`
}

type SubagentStartedEvent struct {
	eventBase
	ParentRunID string `json:"parent_run_id"`
	Description string `json:"description"`
	Ts          string `json:"ts"`
}

type SubagentFinishedEvent struct {
	eventBase
	ParentRunID string `json:"parent_run_id"`
	Status      string `json:"status"`
	Ts          string `json:"ts"`
}

type SkillInvokedEvent struct {
	Type      string `json:"type"`
	SkillName string `json:"skill_name"`
	Arguments string `json:"arguments"`
	Run       string `json:"run_id"`
	Ts        string `json:"ts"`
}

// Events that do not embed eventBase need explicit method sets. They are kept
// as small value receivers so they satisfy Event without shared state.

func (e SessionCreatedEvent) EventType() string { return e.Type }
func (e SessionCreatedEvent) RunID() string     { return "" }
func (e SessionCreatedEvent) AsMap() map[string]any {
	return asMap(e)
}
func (e SessionMessageReceivedEvent) EventType() string { return e.Type }
func (e SessionMessageReceivedEvent) RunID() string     { return "" }
func (e SessionMessageReceivedEvent) AsMap() map[string]any {
	return asMap(e)
}
func (e SessionWaitingForInputEvent) EventType() string { return e.Type }
func (e SessionWaitingForInputEvent) RunID() string     { return "" }
func (e SessionWaitingForInputEvent) AsMap() map[string]any {
	return asMap(e)
}
func (e SessionResumedEvent) EventType() string { return e.Type }
func (e SessionResumedEvent) RunID() string     { return "" }
func (e SessionResumedEvent) AsMap() map[string]any {
	return asMap(e)
}
func (e SessionClosedEvent) EventType() string { return e.Type }
func (e SessionClosedEvent) RunID() string     { return "" }
func (e SessionClosedEvent) AsMap() map[string]any {
	return asMap(e)
}
func (e ContextCompactedEvent) EventType() string { return e.Type }
func (e ContextCompactedEvent) RunID() string     { return e.Run }
func (e ContextCompactedEvent) AsMap() map[string]any {
	return asMap(e)
}
func (e SkillInvokedEvent) EventType() string { return e.Type }
func (e SkillInvokedEvent) RunID() string     { return e.Run }
func (e SkillInvokedEvent) AsMap() map[string]any {
	return asMap(e)
}

// embedded events get their AsMap through a shared helper; Go requires the
// method on each concrete type, so they are declared below.
func (e CoreStartedEvent) AsMap() map[string]any         { return asMap(e) }
func (e RunStartedEvent) AsMap() map[string]any          { return asMap(e) }
func (e RunFinishedEvent) AsMap() map[string]any         { return asMap(e) }
func (e StepStartedEvent) AsMap() map[string]any         { return asMap(e) }
func (e StepFinishedEvent) AsMap() map[string]any        { return asMap(e) }
func (e ToolCallStartedEvent) AsMap() map[string]any     { return asMap(e) }
func (e ToolCallFinishedEvent) AsMap() map[string]any    { return asMap(e) }
func (e ToolCallFailedEvent) AsMap() map[string]any      { return asMap(e) }
func (e LlmTokenEvent) AsMap() map[string]any            { return asMap(e) }
func (e LlmUsageEvent) AsMap() map[string]any            { return asMap(e) }
func (e LlmModelSelectedEvent) AsMap() map[string]any    { return asMap(e) }
func (e LogLineEvent) AsMap() map[string]any             { return asMap(e) }
func (e PermissionRequestedEvent) AsMap() map[string]any { return asMap(e) }
func (e PermissionGrantedEvent) AsMap() map[string]any   { return asMap(e) }
func (e PermissionDeniedEvent) AsMap() map[string]any    { return asMap(e) }
func (e SubagentStartedEvent) AsMap() map[string]any     { return asMap(e) }
func (e SubagentFinishedEvent) AsMap() map[string]any    { return asMap(e) }

func init() {
	RegisterEvent("core.started", func(raw json.RawMessage) (Event, error) {
		var e CoreStartedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("run.started", func(raw json.RawMessage) (Event, error) {
		var e RunStartedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("run.finished", func(raw json.RawMessage) (Event, error) {
		var e RunFinishedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("step.started", func(raw json.RawMessage) (Event, error) {
		var e StepStartedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("step.finished", func(raw json.RawMessage) (Event, error) {
		var e StepFinishedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("tool.call_started", func(raw json.RawMessage) (Event, error) {
		var e ToolCallStartedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("tool.call_finished", func(raw json.RawMessage) (Event, error) {
		var e ToolCallFinishedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("tool.call_failed", func(raw json.RawMessage) (Event, error) {
		var e ToolCallFailedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("llm.token", func(raw json.RawMessage) (Event, error) {
		var e LlmTokenEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("llm.usage", func(raw json.RawMessage) (Event, error) {
		var e LlmUsageEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("llm.model_selected", func(raw json.RawMessage) (Event, error) {
		var e LlmModelSelectedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("log.line", func(raw json.RawMessage) (Event, error) {
		var e LogLineEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("session.created", func(raw json.RawMessage) (Event, error) {
		var e SessionCreatedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("session.message_received", func(raw json.RawMessage) (Event, error) {
		var e SessionMessageReceivedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("session.waiting_for_input", func(raw json.RawMessage) (Event, error) {
		var e SessionWaitingForInputEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("session.resumed", func(raw json.RawMessage) (Event, error) {
		var e SessionResumedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("session.closed", func(raw json.RawMessage) (Event, error) {
		var e SessionClosedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("context.compacted", func(raw json.RawMessage) (Event, error) {
		var e ContextCompactedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("permission.requested", func(raw json.RawMessage) (Event, error) {
		var e PermissionRequestedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("permission.granted", func(raw json.RawMessage) (Event, error) {
		var e PermissionGrantedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("permission.denied", func(raw json.RawMessage) (Event, error) {
		var e PermissionDeniedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("subagent.started", func(raw json.RawMessage) (Event, error) {
		var e SubagentStartedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("subagent.finished", func(raw json.RawMessage) (Event, error) {
		var e SubagentFinishedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
	RegisterEvent("skill.invoked", func(raw json.RawMessage) (Event, error) {
		var e SkillInvokedEvent
		err := json.Unmarshal(raw, &e)
		return e, err
	})
}
