package permission

import (
	"context"
	"encoding/json"
	"regexp"
	"sync"
	"time"

	"kama/internal/protocol"
)

type sessionToolKey struct {
	sessionID string
	toolName  string
}

type pendingRequest struct {
	decisions chan string // buffer 1, so Respond never blocks
	sessionID string
	toolName  string
}

// Manager evaluates permissions, parks ASK results until the client replies,
// and keeps session/persistent "always" caches (manager.py:37-56).
type Manager struct {
	mu               sync.Mutex
	persistMu        sync.Mutex // serializes always_* snapshot → disk write
	policies         map[string]ToolPolicy
	policyFile       string // empty disables persistence
	timeout          time.Duration
	pending          map[string]*pendingRequest
	sessionAlways    map[sessionToolKey]string
	persistentAlways map[string]string
}

// NewManager builds a manager. A nil policies map uses DefaultPolicies; an
// empty policyFile disables both loading and saving; timeout <= 0 waits forever.
func NewManager(policies map[string]ToolPolicy, policyFile string, timeout time.Duration) *Manager {
	if policies == nil {
		policies = DefaultPolicies()
	}
	persistent := make(map[string]string)
	if policyFile != "" {
		persistent = LoadPolicyFile(policyFile)
	}
	return &Manager{
		policies:         policies,
		policyFile:       policyFile,
		timeout:          timeout,
		pending:          make(map[string]*pendingRequest),
		sessionAlways:    make(map[sessionToolKey]string),
		persistentAlways: persistent,
	}
}

// Evaluate runs the four static tiers without parking. Unknown tools fall
// back to ASK.
func (m *Manager) Evaluate(toolName string, params map[string]any) Decision {
	policy, ok := m.policies[toolName]
	if !ok {
		return DecisionAsk
	}
	return Evaluate(toolName, params, &policy)
}

// CheckAndWait runs the six runtime tiers (manager.py:65-146). When an
// approval is required it registers a pending request, emits
// permission.requested through emit, and blocks until Respond, timeout, or
// context cancellation resolves it.
func (m *Manager) CheckAndWait(ctx context.Context, runID, toolUseID, toolName, sessionID string, params map[string]any, emit func(protocol.Event)) (bool, string) {
	policy, hasPolicy := m.policies[toolName]
	command := ""
	if toolName == "bash" {
		command = commandParam(params)
	}

	// Tier 1: deny_patterns (bash only), never bypassable by caches.
	if command != "" && hasPolicy {
		for _, pattern := range policy.DenyPatterns {
			re, err := regexp.Compile(pattern)
			if err != nil {
				continue
			}
			if re.MatchString(command) {
				return false, "auto_deny"
			}
		}
	}

	// Tier 2: outside-cwd forces ASK and skips every cache/shortcut.
	outsideCwd := command != "" && MatchesOutsideCwd(command)

	if !outsideCwd {
		// Tier 3: session always cache.
		m.mu.Lock()
		cached, found := m.sessionAlways[sessionToolKey{sessionID, toolName}]
		m.mu.Unlock()
		if found {
			return cached == "allow", "auto_" + cached
		}

		// Tier 4: persistent always cache (cross-session).
		m.mu.Lock()
		cached, found = m.persistentAlways[toolName]
		m.mu.Unlock()
		if found {
			return cached == "allow", "auto_" + cached
		}

		// Tier 5: allow_patterns (bash only).
		if command != "" && hasPolicy {
			for _, pattern := range policy.AllowPatterns {
				re, err := regexp.Compile(pattern)
				if err != nil {
					continue
				}
				if re.MatchString(command) {
					return true, "auto_allow"
				}
			}
		}

		// Tier 6: tool default. ASK (or an unregistered tool) falls through.
		if hasPolicy {
			switch policy.Default {
			case DecisionAllow:
				return true, "auto_allow"
			case DecisionDeny:
				return false, "auto_deny"
			}
		}
	}

	// ASK path: register before emitting so a synchronous Respond can find it.
	request := &pendingRequest{
		decisions: make(chan string, 1),
		sessionID: sessionID,
		toolName:  toolName,
	}
	m.mu.Lock()
	m.pending[toolUseID] = request
	m.mu.Unlock()

	if emit != nil {
		encoded, err := json.Marshal(params)
		if err != nil || encoded == nil {
			encoded = json.RawMessage("{}")
		}
		emit(protocol.PermissionRequestedEvent{
			Type:         "permission.requested",
			Run:          runID,
			ToolUseID:    toolUseID,
			ToolName:     toolName,
			Params:       encoded,
			ParamPreview: ParamPreview(toolName, params),
			SessionID:    sessionID,
			Ts:           protocol.NowISO(),
		})
	}

	var timer *time.Timer
	var timerC <-chan time.Time
	if m.timeout > 0 {
		timer = time.NewTimer(m.timeout)
		timerC = timer.C
		defer timer.Stop()
	}

	select {
	case decision := <-request.decisions:
		return m.applyResponse(decision, sessionID, toolName), decision
	case <-timerC:
		m.dropPending(toolUseID, request)
		return false, "timeout"
	case <-ctx.Done():
		// Cancellation is a safety net so no caller can hang forever when
		// no explicit timeout is configured.
		m.dropPending(toolUseID, request)
		return false, "timeout"
	}
}

// Respond resolves a pending approval. Unknown IDs are silently ignored and
// the send never blocks.
func (m *Manager) Respond(toolUseID string, decision string) {
	m.mu.Lock()
	request := m.pending[toolUseID]
	delete(m.pending, toolUseID)
	m.mu.Unlock()
	if request == nil {
		return
	}
	select {
	case request.decisions <- decision:
	default:
	}
}

// CancelSession rejects every pending approval belonging to a session with
// deny_once so no waiter can hang after a client disconnect.
func (m *Manager) CancelSession(sessionID string) {
	m.mu.Lock()
	var targets []*pendingRequest
	for toolUseID, request := range m.pending {
		if request.sessionID == sessionID {
			targets = append(targets, request)
			delete(m.pending, toolUseID)
		}
	}
	m.mu.Unlock()

	for _, request := range targets {
		select {
		case request.decisions <- "deny_once":
		default:
		}
	}
}

func (m *Manager) dropPending(toolUseID string, request *pendingRequest) {
	m.mu.Lock()
	if m.pending[toolUseID] == request {
		delete(m.pending, toolUseID)
	}
	m.mu.Unlock()
}

// applyResponse mirrors manager.py:158-190. Persistence failures are
// intentionally swallowed, matching the Python logger.exception behavior.
// persistMu is held from the in-memory update through the disk write so two
// concurrent always_* approvals cannot overwrite each other's snapshot.
func (m *Manager) applyResponse(decision, sessionID, toolName string) bool {
	allow := decision == "allow_once" || decision == "always_allow"

	switch decision {
	case "always_allow", "always_deny":
		value := "allow"
		if decision == "always_deny" {
			value = "deny"
		}
		m.persistMu.Lock()
		defer m.persistMu.Unlock()

		m.mu.Lock()
		m.sessionAlways[sessionToolKey{sessionID, toolName}] = value
		m.persistentAlways[toolName] = value
		snapshot := copyStringMap(m.persistentAlways)
		m.mu.Unlock()

		if m.policyFile != "" {
			_ = SavePolicyFile(snapshot, m.policyFile)
		}
	}
	return allow
}

func copyStringMap(src map[string]string) map[string]string {
	out := make(map[string]string, len(src))
	for key, value := range src {
		out[key] = value
	}
	return out
}
