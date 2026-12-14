package protocol

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Method names (core/bus/commands.py discriminators).
const (
	MethodPing           = "core.ping"
	MethodAgentRun       = "agent.run"
	MethodSubscribe      = "event.subscribe"
	MethodSessionCreate  = "session.create"
	MethodSessionSend    = "session.send_message"
	MethodSessionHistory = "session.get_history"
	MethodSessionClose   = "session.close"
	MethodPermRespond    = "permission.respond"
	MethodSessionCompact = "session.compact"
)

// ParamError models pydantic's ValidationError at the transport boundary: the
// server maps it to INVALID_REQUEST with message "Invalid params" and data set
// to the detail string. Stable type, Go-owned wording (tests assert code+prefix).
type ParamError struct{ Detail string }

func (e *ParamError) Error() string { return e.Detail }

func paramMissing(field string) error {
	return &ParamError{Detail: "missing required field: " + field}
}
func paramType(field, want string) error {
	return &ParamError{Detail: fmt.Sprintf("field %s must be %s", field, want)}
}

// --- command params (pydantic extra="ignore" in source: unknown keys ignored) ---

type PingParams struct {
	Client string `json:"client"`
}

type AgentRunParams struct {
	Goal string `json:"goal"`
}

type SubscribeParams struct {
	Topics        []string `json:"topics"`
	Scope         string   `json:"scope"`
	ReplayFromRun *string  `json:"replay_from_run"`
}

type SessionCreateParams struct {
	Mode  string `json:"mode"`
	Title string `json:"title"`
}

type SessionSendParams struct {
	SessionID string `json:"session_id"`
	Content   string `json:"content"`
}

type SessionHistoryParams struct {
	SessionID string `json:"session_id"`
}

type SessionCloseParams struct {
	SessionID string `json:"session_id"`
}

type PermRespondParams struct {
	ToolUseID string `json:"tool_use_id"`
	Decision  string `json:"decision"`
}

type SessionCompactParams struct {
	SessionID string `json:"session_id"`
	Focus     string `json:"focus"`
}

// --- command results ---

type PongResult struct {
	ServerVersion string `json:"server_version"`
	UptimeMS      int64  `json:"uptime_ms"`
	ReceivedAt    string `json:"received_at"`
}

type AgentRunResult struct {
	RunID string `json:"run_id"`
}

type SubscribeResult struct {
	SubscriptionID string `json:"subscription_id"`
	ReplayedCount  int    `json:"replayed_count"`
}

type SessionCreateResult struct {
	SessionID string `json:"session_id"`
	Status    string `json:"status"`
}

type SessionSendResult struct {
	RunID string `json:"run_id"`
}

type SessionHistoryResult struct {
	Messages []map[string]any `json:"messages"`
}

type SessionCloseResult struct {
	Status string `json:"status"`
}

type PermRespondResult struct {
	OK bool `json:"ok"`
}

type SessionCompactResult struct {
	SummaryTokens int `json:"summary_tokens"`
	SavedTokens   int `json:"saved_tokens"`
}

// decodeObject rejects non-object params before field validation.
func decodeObject(raw json.RawMessage) (map[string]json.RawMessage, error) {
	if len(raw) == 0 {
		return map[string]json.RawMessage{}, nil
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, &ParamError{Detail: "params must be an object"}
	}
	if m == nil {
		return nil, &ParamError{Detail: "params must be an object"}
	}
	return m, nil
}

func reqString(m map[string]json.RawMessage, key string) (string, error) {
	raw, ok := m[key]
	if !ok {
		return "", paramMissing(key)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", paramType(key, "a string")
	}
	return s, nil
}

func optString(m map[string]json.RawMessage, key, def string) (string, error) {
	raw, ok := m[key]
	if !ok {
		return def, nil
	}
	if string(raw) == "null" {
		return def, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", paramType(key, "a string")
	}
	return s, nil
}

func reqStringSlice(m map[string]json.RawMessage, key string) ([]string, error) {
	raw, ok := m[key]
	if !ok {
		return nil, paramMissing(key)
	}
	var s []string
	if err := json.Unmarshal(raw, &s); err != nil || s == nil {
		return nil, paramType(key, "an array of strings")
	}
	return s, nil
}

func optNullableString(m map[string]json.RawMessage, key string) (*string, error) {
	raw, ok := m[key]
	if !ok || string(raw) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, paramType(key, "a string or null")
	}
	return &s, nil
}

// DecodeCommand validates params for the given method, applying source
// defaults. It never looks at params.type — routing is method-only in source.
func DecodeCommand(method string, raw json.RawMessage) (any, error) {
	m, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	switch method {
	case MethodPing:
		// Source handler does no validation: client defaults to "unknown".
		client, err := optString(m, "client", "unknown")
		if err != nil {
			return PingParams{Client: "unknown"}, nil
		}
		return PingParams{Client: client}, nil
	case MethodAgentRun:
		goal, err := reqString(m, "goal")
		if err != nil {
			return nil, err
		}
		return AgentRunParams{Goal: goal}, nil
	case MethodSubscribe:
		topics, err := reqStringSlice(m, "topics")
		if err != nil {
			return nil, err
		}
		scope, err := optString(m, "scope", "global")
		if err != nil {
			return nil, err
		}
		replay, err := optNullableString(m, "replay_from_run")
		if err != nil {
			return nil, err
		}
		return SubscribeParams{Topics: topics, Scope: scope, ReplayFromRun: replay}, nil
	case MethodSessionCreate:
		mode, err := optString(m, "mode", "chat")
		if err != nil {
			return nil, err
		}
		if mode != "one_shot" && mode != "chat" {
			return nil, paramType("mode", "one_shot or chat")
		}
		title, err := optString(m, "title", "")
		if err != nil {
			return nil, err
		}
		return SessionCreateParams{Mode: mode, Title: title}, nil
	case MethodSessionSend:
		sid, err := reqString(m, "session_id")
		if err != nil {
			return nil, err
		}
		content, err := reqString(m, "content")
		if err != nil {
			return nil, err
		}
		return SessionSendParams{SessionID: sid, Content: content}, nil
	case MethodSessionHistory:
		sid, err := reqString(m, "session_id")
		if err != nil {
			return nil, err
		}
		return SessionHistoryParams{SessionID: sid}, nil
	case MethodSessionClose:
		sid, err := reqString(m, "session_id")
		if err != nil {
			return nil, err
		}
		return SessionCloseParams{SessionID: sid}, nil
	case MethodPermRespond:
		id, err := reqString(m, "tool_use_id")
		if err != nil {
			return nil, err
		}
		decision, err := reqString(m, "decision")
		if err != nil {
			return nil, err
		}
		return PermRespondParams{ToolUseID: id, Decision: decision}, nil
	case MethodSessionCompact:
		sid, err := reqString(m, "session_id")
		if err != nil {
			return nil, err
		}
		focus, err := optString(m, "focus", "")
		if err != nil {
			return nil, err
		}
		return SessionCompactParams{SessionID: sid, Focus: focus}, nil
	default:
		return nil, &ParamError{Detail: "unknown method: " + method}
	}
}

// DecodeResult decodes a golden result line using the preceding command's
// method. Results have no "type" discriminator in source.
func DecodeResult(method string, raw json.RawMessage) (any, error) {
	var v any
	switch method {
	case MethodPing:
		v = &PongResult{}
	case MethodAgentRun, MethodSessionSend:
		v = &AgentRunResult{}
	case MethodSubscribe:
		v = &SubscribeResult{}
	case MethodSessionCreate:
		v = &SessionCreateResult{}
	case MethodSessionHistory:
		v = &SessionHistoryResult{}
	case MethodSessionClose:
		v = &SessionCloseResult{}
	case MethodPermRespond:
		v = &PermRespondResult{}
	case MethodSessionCompact:
		v = &SessionCompactResult{}
	default:
		return nil, fmt.Errorf("unknown result method: %s", method)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, err
	}
	return v, nil
}

// MethodOfCommand extracts the discriminator from a raw command line.
func MethodOfCommand(raw json.RawMessage) (string, error) {
	var probe struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return "", err
	}
	if probe.Type == "" {
		return "", fmt.Errorf("command has no type")
	}
	return strings.TrimSpace(probe.Type), nil
}
