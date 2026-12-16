package app

import (
	"context"
	"encoding/json"
	"log/slog"

	"kama/internal/agent"
	"kama/internal/llm"
	"kama/internal/protocol"
)

// agentRunHandler mirrors app.py:86-98: create a one_shot session, start the
// run in the background and return run_id immediately.
func (a *App) agentRunHandler(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	decoded, err := protocol.DecodeCommand(protocol.MethodAgentRun, params)
	if err != nil {
		return nil, err
	}
	cmd := decoded.(protocol.AgentRunParams)
	title := []rune(cmd.Goal)
	if len(title) > 40 {
		title = title[:40]
	}
	sess, err := a.sessions.Create("one_shot", string(title))
	if err != nil {
		return nil, err
	}
	runID := agent.NewRunID()
	a.runWG.Add(1)
	go func() {
		defer a.runWG.Done()
		if _, err := a.sessions.SendMessage(a.runCtx, sess.ID, cmd.Goal, runID); err != nil {
			a.log.Error("agent.run failed", "run_id", runID, "error", err)
		}
	}()
	return json.Marshal(protocol.AgentRunResult{RunID: runID})
}

func (a *App) sessionCreateHandler(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	decoded, err := protocol.DecodeCommand(protocol.MethodSessionCreate, params)
	if err != nil {
		return nil, err
	}
	cmd := decoded.(protocol.SessionCreateParams)
	sess, err := a.sessions.Create(cmd.Mode, cmd.Title)
	if err != nil {
		return nil, err
	}
	return json.Marshal(protocol.SessionCreateResult{SessionID: sess.ID, Status: sess.Status})
}

func (a *App) sessionSendHandler(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	decoded, err := protocol.DecodeCommand(protocol.MethodSessionSend, params)
	if err != nil {
		return nil, err
	}
	cmd := decoded.(protocol.SessionSendParams)
	runID, err := a.sessions.SendMessage(ctx, cmd.SessionID, cmd.Content, "")
	if err != nil {
		return nil, err
	}
	return json.Marshal(protocol.SessionSendResult{RunID: runID})
}

func (a *App) sessionHistoryHandler(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	decoded, err := protocol.DecodeCommand(protocol.MethodSessionHistory, params)
	if err != nil {
		return nil, err
	}
	cmd := decoded.(protocol.SessionHistoryParams)
	messages, err := a.sessions.History(cmd.SessionID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(protocol.SessionHistoryResult{Messages: messagesToMaps(messages)})
}

func (a *App) sessionCloseHandler(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	decoded, err := protocol.DecodeCommand(protocol.MethodSessionClose, params)
	if err != nil {
		return nil, err
	}
	cmd := decoded.(protocol.SessionCloseParams)
	if err := a.sessions.Close(cmd.SessionID); err != nil {
		return nil, err
	}
	return json.Marshal(protocol.SessionCloseResult{Status: "closed"})
}

func (a *App) sessionCompactHandler(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	decoded, err := protocol.DecodeCommand(protocol.MethodSessionCompact, params)
	if err != nil {
		return nil, err
	}
	cmd := decoded.(protocol.SessionCompactParams)
	result, err := a.sessions.Compact(ctx, cmd.SessionID, cmd.Focus)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

// permissionRespondHandler mirrors app.py:130-140: ok=true even when no
// PermissionManager is wired, and the decision string is not validated here.
func (a *App) permissionRespondHandler(_ context.Context, params json.RawMessage) (json.RawMessage, error) {
	decoded, err := protocol.DecodeCommand(protocol.MethodPermRespond, params)
	if err != nil {
		return nil, err
	}
	cmd := decoded.(protocol.PermRespondParams)
	a.log.Info("permission.respond received", slog.String("tool_use_id", cmd.ToolUseID),
		slog.String("decision", cmd.Decision))
	if a.permission != nil {
		a.permission.Respond(cmd.ToolUseID, cmd.Decision)
	}
	return json.Marshal(protocol.PermRespondResult{OK: true})
}

func messagesToMaps(messages []llm.Message) []map[string]any {
	out := make([]map[string]any, 0, len(messages))
	for _, msg := range messages {
		var content any
		if err := json.Unmarshal(msg.Content, &content); err != nil {
			content = ""
		}
		out = append(out, map[string]any{"role": msg.Role, "content": content})
	}
	return out
}
