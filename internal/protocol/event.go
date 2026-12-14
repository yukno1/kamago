package protocol

import (
	"encoding/json"
	"fmt"
)

// Event is the in-process event interface. Each concrete event implements
// EventType() returning its wire "type" discriminator (e.g. "run.started").
//
// RunID and AsMap were added in P1: the broadcaster needs run_id for `run:`
// scope filtering, and golden tests need a canonical map form for key-set
// comparison. eventBase (in events.go) implements all three methods.
type Event interface {
	EventType() string
	RunID() string
	AsMap() map[string]any
}

// EventDecoder decodes a raw event object into its concrete type.
type EventDecoder func(raw json.RawMessage) (Event, error)

var eventRegistry = map[string]EventDecoder{}

// RegisterEvent registers a decoder for an event type. P1 fills the registry
// with the 24 classes from core/bus/events.py; later registrations win.
func RegisterEvent(eventType string, decoder EventDecoder) {
	eventRegistry[eventType] = decoder
}

// DecodeEvent looks up the type discriminator and decodes the event body.
func DecodeEvent(eventType string, raw json.RawMessage) (Event, error) {
	decoder, ok := eventRegistry[eventType]
	if !ok {
		return nil, &HandlerError{Code: InvalidRequest, Message: "unknown event type: " + eventType}
	}
	return decoder(raw)
}

// EventTypes returns every registered discriminator (useful for tests and the
// future protocol doc generator). Sorted for stable output.
func EventTypes() []string {
	out := make([]string, 0, len(eventRegistry))
	for t := range eventRegistry {
		out = append(out, t)
	}
	sortStrings(out)
	return out
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// asMap is the canonical Event.AsMap implementation: marshal the concrete
// struct (which preserves pydantic-style field order) then decode to a map.
func asMap(v any) map[string]any {
	raw, err := json.Marshal(v)
	if err != nil {
		return map[string]any{}
	}
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return map[string]any{}
	}
	return out
}

// RawEvent is a fallback for wire events whose type is not in the registry.
// It preserves the exact payload so clients never drop an unknown event.
type RawEvent map[string]any

func (r RawEvent) EventType() string {
	if t, ok := r["type"].(string); ok {
		return t
	}
	return ""
}
func (r RawEvent) RunID() string {
	if id, ok := r["run_id"].(string); ok {
		return id
	}
	return ""
}
func (r RawEvent) AsMap() map[string]any { return map[string]any(r) }

// DecodeRawEvent decodes an event object without requiring a registered type.
// Used by the client so unknown future event kinds still reach handlers.
func DecodeRawEvent(raw json.RawMessage) (Event, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, fmt.Errorf("decode event: %w", err)
	}
	return RawEvent(m), nil
}
