package transport

import (
	"encoding/json"
	"fmt"
	"sync"

	"kama/internal/protocol"
	"kama/internal/trace"
)

type Subscription struct {
	ID     string
	Conn   *Conn
	Topics []string
	Scope  string
}

// Broadcaster mirrors core/transport/ipc_broadcaster.py. It receives events
// from the EventBus via Handle and fans them out to matching subscriptions.
type Broadcaster struct {
	mu     sync.RWMutex
	subs   []*Subscription
	nextID int
	trace  *trace.Writer
	nowISO func() string
}

func NewBroadcaster(tw *trace.Writer) *Broadcaster {
	return &Broadcaster{trace: tw, nowISO: protocol.NowISO}
}

// Subscribe registers a connection for a set of topic patterns and a scope.
// Multiple subscriptions per connection are allowed (source behavior).
func (b *Broadcaster) Subscribe(conn *Conn, topics []string, scope string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	id := fmt.Sprintf("sub-%08x", b.nextID)
	b.subs = append(b.subs, &Subscription{ID: id, Conn: conn, Topics: topics, Scope: scope})
	return id
}

// Unsubscribe removes every subscription belonging to a connection (identity).
func (b *Broadcaster) Unsubscribe(conn *Conn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.subs[:0]
	for _, s := range b.subs {
		if s.Conn != conn {
			kept = append(kept, s)
		}
	}
	b.subs = kept
}

func scopeMatches(scope, runID string) bool {
	if scope == "global" {
		return true
	}
	if len(scope) > 4 && scope[:4] == "run:" {
		return scope[4:] == runID
	}
	return false
}

func topicsMatch(topics []string, eventType string) bool {
	for _, pattern := range topics {
		if topicMatch(pattern, eventType) {
			return true
		}
	}
	return false
}

// Handle is the EventBus subscriber. It pushes a kind=="event" envelope to
// every matching subscription and emits one `push` trace per delivery.
func (b *Broadcaster) Handle(ev protocol.Event) {
	data := ev.AsMap()
	eventType := ev.EventType()
	runID := ev.RunID()

	b.mu.RLock()
	snapshot := append([]*Subscription(nil), b.subs...)
	b.mu.RUnlock()

	for _, sub := range snapshot {
		if !topicsMatch(sub.Topics, eventType) || !scopeMatches(sub.Scope, runID) {
			continue
		}
		line, err := json.Marshal(map[string]any{"kind": "event", "event": data})
		if err != nil {
			continue
		}
		if !sub.Conn.Enqueue(append(line, '\n')) {
			continue // connection closed between snapshot and enqueue
		}
		if b.trace != nil {
			payload, _ := json.Marshal(map[string]any{"sub_id": sub.ID, "event_type": eventType})
			clientID := sub.Conn.Remote
			b.trace.Emit(trace.Record{
				Ts:        b.nowISO(),
				Direction: trace.CoreToClient,
				Layer:     trace.LayerIPC,
				Kind:      trace.KindPush,
				RunID:     stringPtrOrNil(runID),
				ClientID:  &clientID,
				Data:      payload,
			})
		}
	}
}

func stringPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
