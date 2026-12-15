package trace

import "encoding/json"

// Direction values used by core/trace/record.py.
const (
	ClientToCore = "CLIENT→CORE"
	CoreToClient = "CORE→CLIENT"
	Core         = "CORE"
	CoreToLLM    = "CORE→LLM"
	LLMToCore    = "LLM→CORE"
)

// Layer values.
const (
	LayerIPC   = "ipc"
	LayerEvent = "event"
	LayerLLM   = "llm"
)

// Kind values: 5 IPC/event kinds from P1 plus the two LLM trace kinds (P2).
const (
	KindCommand     = "command"
	KindResponse    = "response"
	KindError       = "error"
	KindPush        = "push"
	KindEvent       = "event"
	KindAPICall     = "api_call"
	KindAPIResponse = "api_response"
)

// Record mirrors core/trace/record.py:8-22. Optional fields are pointers so
// null is preserved on the wire exactly as pydantic emits it.
type Record struct {
	Ts        string          `json:"ts"`
	Direction string          `json:"direction"`
	Layer     string          `json:"layer"`
	Kind      string          `json:"kind"`
	RunID     *string         `json:"run_id"`
	Step      *int            `json:"step"`
	ClientID  *string         `json:"client_id"`
	Data      json.RawMessage `json:"data"`
}
