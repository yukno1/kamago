package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"kama/internal/agent"
	"kama/internal/builtin"
	"kama/internal/compact"
	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/protocol"
)

// Runner is the narrow execution seam used by SessionManager. agent.Runner
// satisfies it structurally; session never imports the concrete runner.
type Runner interface {
	Run(ctx context.Context, in agent.RunInput) (agent.RunOutcome, error)
}

// ResolvedSkill is the consumer-side shape of a resolved slash-command skill.
// app adapts skills.Loader to this so session stays independent of the loader.
type ResolvedSkill struct {
	Template     string
	AllowedTools []string
}

// Render replaces $ARGUMENTS with the user-supplied arguments (loader.py:131-133).
func (s *ResolvedSkill) Render(arguments string) string {
	return strings.ReplaceAll(s.Template, "$ARGUMENTS", arguments)
}

// SkillResolver is the narrow seam for server-side "/" skill resolution.
type SkillResolver interface {
	Resolve(name string) *ResolvedSkill
}

// Deps carries injected collaborators so session stays independent of app.
type Deps struct {
	Store            *Store
	Runner           Runner
	Bus              *eventbus.Bus
	ProviderFactory  func() (llm.Provider, error)
	CancelSession    func(sessionID string)
	TaskStoreFactory func(dir string) (builtin.TaskStore, error)
	SkillResolver    SkillResolver
}

// Manager mirrors core/session/manager.py. Sessions are indexed in memory
// only: restarting the daemon drops the index (D4, old sid -> -32010).
type Manager struct {
	deps     Deps
	sessions map[string]*Session
	locks    map[string]*sync.Mutex
	mu       sync.Mutex
}

func NewManager(deps Deps) *Manager {
	return &Manager{
		deps: deps, sessions: map[string]*Session{}, locks: map[string]*sync.Mutex{},
	}
}

func (m *Manager) get(sid string) (*Session, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sess, ok := m.sessions[sid]
	if !ok {
		return nil, &protocol.HandlerError{Code: protocol.SessionNotFound, Message: "session not found"}
	}
	return sess, nil
}

func (m *Manager) lockFor(sid string) *sync.Mutex {
	m.mu.Lock()
	defer m.mu.Unlock()
	lock, ok := m.locks[sid]
	if !ok {
		lock = &sync.Mutex{}
		m.locks[sid] = lock
	}
	return lock
}

// tryLock mirrors `lock.locked()` -> -32012 (busy check before acquisition).
func (m *Manager) tryLock(sid string) (*sync.Mutex, error) {
	lock := m.lockFor(sid)
	if !lock.TryLock() {
		return nil, &protocol.HandlerError{Code: protocol.SessionBusy, Message: "session busy"}
	}
	return lock, nil
}

// Create generates sess-<12 hex>, writes meta.json and emits session.created.
func (m *Manager) Create(mode, title string) (*Session, error) {
	sid := "sess-" + agent.NewUUIDHex()[:12]
	now := protocol.NowISO()
	sess := &Session{
		ID: sid, Mode: mode, Status: StatusActive, Title: title,
		CreatedAt: now, UpdatedAt: now, RunIDs: []string{},
	}
	if err := m.deps.Store.WriteMeta(sess); err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.sessions[sid] = sess
	m.locks[sid] = &sync.Mutex{}
	m.mu.Unlock()
	m.deps.Bus.Publish(context.Background(), protocol.SessionCreatedEvent{
		Type: "session.created", SessionID: sid, Mode: mode, Ts: now,
	})
	return sess, nil
}

// SendMessage mirrors manager.py:75-147. A leading "/" is archived verbatim
// and additionally resolved into a skill goal/override/whitelist in P5.
func (m *Manager) SendMessage(ctx context.Context, sid, content, runID string) (string, error) {
	sess, err := m.get(sid)
	if err != nil {
		return "", err
	}
	lock, err := m.tryLock(sid)
	if err != nil {
		return "", err
	}
	defer lock.Unlock()

	if sess.Status == StatusClosed {
		return "", &protocol.HandlerError{Code: protocol.SessionClosed, Message: "session already closed"}
	}
	if sess.Status == StatusWaitingForInput {
		m.deps.Bus.Publish(ctx, protocol.SessionResumedEvent{
			Type: "session.resumed", SessionID: sid, Ts: protocol.NowISO(),
		})
	}

	contentRaw, _ := json.Marshal(content)
	if err := m.deps.Store.AppendMessage(sid, "user", contentRaw, ""); err != nil {
		return "", err
	}
	m.deps.Bus.Publish(ctx, protocol.SessionMessageReceivedEvent{
		Type: "session.message_received", SessionID: sid, Content: content, Ts: protocol.NowISO(),
	})

	if sess.Title == "" {
		chars := []rune(content)
		if len(chars) > 40 {
			chars = chars[:40]
		}
		sess.Title = string(chars)
	}
	if runID == "" {
		runID = agent.NewRunID()
	}
	sess.RunIDs = append(sess.RunIDs, runID)
	sess.UpdatedAt = protocol.NowISO()
	if err := m.deps.Store.WriteMeta(sess); err != nil {
		return "", err
	}

	// Skill resolution happens server-side, after the raw "/cmd" is archived
	// (manager.py:100-119). An unknown slash command is not an error.
	goal := content
	var systemOverride string
	var whitelist []string
	if strings.HasPrefix(content, "/") && m.deps.SkillResolver != nil {
		// Python uses content[1:].split(None, 1): skill name is the first
		// whitespace-delimited token and arguments is everything after that
		// first whitespace run, with surrounding whitespace stripped.
		rest := strings.TrimSpace(content[1:])
		if idx := strings.IndexFunc(rest, unicode.IsSpace); idx >= 0 || rest != "" {
			skillName := rest
			arguments := ""
			if idx >= 0 {
				skillName = rest[:idx]
				arguments = strings.TrimSpace(rest[idx:])
			}
			if skill := m.deps.SkillResolver.Resolve(skillName); skill != nil {
				goal = skill.Render(arguments)
				systemOverride = skill.Template // source uses the unrendered template
				if len(skill.AllowedTools) > 0 {
					whitelist = skill.AllowedTools
				}
				m.deps.Bus.Publish(ctx, protocol.SkillInvokedEvent{
					Type: "skill.invoked", SkillName: skillName, Arguments: arguments,
					Run: runID, Ts: protocol.NowISO(),
				})
			}
		}
	}

	history, err := m.deps.Store.ReadMessages(sid)
	if err != nil {
		return "", err
	}
	outcome, err := m.deps.Runner.Run(ctx, agent.RunInput{
		RunID:            runID,
		Goal:             goal,
		SystemOverride:   systemOverride,
		Whitelist:        whitelist,
		SessionID:        sid,
		SessionDir:       m.deps.Store.SessionDir(sid),
		RunDir:           filepath.Join(m.deps.Store.RunsDir(sid), runID),
		History:          history,
		Notes:            m.deps.Store.ReadNotes(sid),
		GlobalContext:    loadContextFile("~/.kama/context.md"),
		ProjectContext:   loadContextFile(".kama/context.md"),
		NoteSink:         &noteSink{store: m.deps.Store, sid: sid, runID: runID},
		TaskStoreFactory: m.deps.TaskStoreFactory,
	})
	// Source persists whatever the run produced before re-raising cancellation
	// (runner.py:252-256). Append first so messages generated before a cancel
	// are not lost, then propagate the run error if any.
	if appendErr := m.deps.Store.AppendMessages(sid, outcome.NewMessages, runID); appendErr != nil {
		return "", appendErr
	}
	if err != nil {
		return "", err
	}

	sess.UpdatedAt = protocol.NowISO()
	if sess.Mode == ModeOneShot {
		sess.Status = StatusClosed
		m.deps.Bus.Publish(ctx, protocol.SessionClosedEvent{
			Type: "session.closed", SessionID: sid, Ts: sess.UpdatedAt,
		})
	} else {
		sess.Status = StatusWaitingForInput
		m.deps.Bus.Publish(ctx, protocol.SessionWaitingForInputEvent{
			Type: "session.waiting_for_input", SessionID: sid, LastRunID: runID, Ts: sess.UpdatedAt,
		})
	}
	if err := m.deps.Store.WriteMeta(sess); err != nil {
		return "", err
	}
	return runID, nil
}

// Close marks a session closed and denies any pending approvals (plan §5.6).
func (m *Manager) Close(sid string) error {
	sess, err := m.get(sid)
	if err != nil {
		return err
	}
	lock, err := m.tryLock(sid)
	if err != nil {
		return err
	}
	defer lock.Unlock()
	sess.Status = StatusClosed
	sess.UpdatedAt = protocol.NowISO()
	if err := m.deps.Store.WriteMeta(sess); err != nil {
		return err
	}
	m.deps.Bus.Publish(context.Background(), protocol.SessionClosedEvent{
		Type: "session.closed", SessionID: sid, Ts: sess.UpdatedAt,
	})
	if m.deps.CancelSession != nil {
		m.deps.CancelSession(sid)
	}
	return nil
}

// Compact mirrors manager.py:162-185. No provider -> -32020, no summary ->
// -32021; on success the thread is replaced with the synthetic pair.
func (m *Manager) Compact(ctx context.Context, sid, focus string) (*protocol.SessionCompactResult, error) {
	if _, err := m.get(sid); err != nil {
		return nil, err
	}
	lock, err := m.tryLock(sid)
	if err != nil {
		return nil, err
	}
	defer lock.Unlock()

	if m.deps.ProviderFactory == nil {
		return nil, &protocol.HandlerError{Code: protocol.CompactNoProvider, Message: "provider not available for compaction"}
	}
	provider, err := m.deps.ProviderFactory()
	if err != nil || provider == nil {
		return nil, &protocol.HandlerError{Code: protocol.CompactNoProvider, Message: "provider not available for compaction"}
	}
	messages, err := m.deps.Store.ReadMessages(sid)
	if err != nil {
		return nil, err
	}
	result, err := compact.CompactMessages(ctx, messages, provider, focus)
	if err != nil || result == nil {
		return nil, &protocol.HandlerError{Code: protocol.CompactFailed, Message: "compaction failed or not beneficial"}
	}
	replacement := []llm.Message{
		{Role: "user", Content: json.RawMessage(mustJSON(result.SummaryText))},
		{Role: "assistant", Content: json.RawMessage(mustJSON(compact.Continuation))},
	}
	if err := m.deps.Store.WriteCompacted(sid, replacement); err != nil {
		return nil, &protocol.HandlerError{Code: protocol.CompactFailed, Message: "compaction failed or not beneficial"}
	}
	m.deps.Bus.Publish(ctx, protocol.ContextCompactedEvent{
		Type: "context.compacted", SessionID: sid, Run: "",
		OriginalTokens: result.OriginalTokenEstimate,
		SummaryTokens:  result.SummaryTokens,
		Ts:             protocol.NowISO(),
	})
	saved := result.OriginalTokenEstimate - result.SummaryTokens
	if saved < 0 {
		saved = 0
	}
	return &protocol.SessionCompactResult{SummaryTokens: result.SummaryTokens, SavedTokens: saved}, nil
}

// History returns the replayed Anthropic-style message list.
func (m *Manager) History(sid string) ([]llm.Message, error) {
	if _, err := m.get(sid); err != nil {
		return nil, err
	}
	return m.deps.Store.ReadMessages(sid)
}

func loadContextFile(path string) string {
	raw, err := os.ReadFile(expandHome(path))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func mustJSON(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}
