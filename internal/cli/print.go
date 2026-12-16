package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"kama/internal/protocol"
)

// StdoutPrinter mirrors commands/run.py:StdoutPrinter exactly: token events
// stream mid-line, and every other event first closes that line.
type StdoutPrinter struct {
	out      io.Writer
	errOut   io.Writer
	inline   bool
	runStart time.Time
	clock    func() time.Time
}

func newStdoutPrinter(out, errOut io.Writer) *StdoutPrinter {
	return &StdoutPrinter{out: out, errOut: errOut, clock: time.Now}
}

func (p *StdoutPrinter) ensureNewline() {
	if p.inline {
		fmt.Fprint(p.out, "\n")
		p.inline = false
	}
}

// Handle prints one event. Events are the decoded protocol types produced by
// transport.SocketClient's event loop.
// concreteEvent promotes the transport's RawEvent (client parity limitation P1)
// to the registered concrete type when possible, so printers can pattern-match
// typed fields. Unknown event types keep their RawEvent form.
func concreteEvent(ev protocol.Event) protocol.Event {
	raw, err := json.Marshal(ev.AsMap())
	if err != nil {
		return ev
	}
	concrete, err := protocol.DecodeEvent(ev.EventType(), raw)
	if err != nil {
		return ev
	}
	return concrete
}

func (p *StdoutPrinter) Handle(ev protocol.Event) {
	switch e := concreteEvent(ev).(type) {
	case protocol.RunStartedEvent:
		p.runStart = p.clock()
		fmt.Fprintf(p.out, "[run] %s\n", e.RunID())
	case protocol.StepStartedEvent:
		p.ensureNewline()
		fmt.Fprintf(p.out, "[step %d] planning...\n", e.Step)
	case protocol.LlmTokenEvent:
		fmt.Fprint(p.out, e.Token)
		p.inline = true
	case protocol.ToolCallStartedEvent:
		p.ensureNewline()
		fmt.Fprintf(p.out, "[tool] %s %s\n", e.ToolName, pythonJSON(e.Params))
	case protocol.ToolCallFinishedEvent:
		fmt.Fprintf(p.out, "[tool] %s ✓  %dms\n", e.ToolName, e.ElapsedMS)
	case protocol.ToolCallFailedEvent:
		fmt.Fprintf(p.errOut, "[tool] %s ✗  %s\n", e.ToolName, e.ErrorMessage)
	case protocol.StepFinishedEvent:
		p.ensureNewline()
		fmt.Fprintf(p.out, "[step %d] done\n", e.Step)
	case protocol.RunFinishedEvent:
		p.ensureNewline()
		elapsed := p.clock().Sub(p.runStart).Seconds()
		fmt.Fprintf(p.out, "[run] %s  %d steps  %.1fs\n", e.Status, e.Steps, elapsed)
	}
}

// pythonJSON renders an already-encoded JSON value with Python json.dumps'
// default separators (", " and ": ") while preserving key order and UTF-8.
// json.Marshal would compact it and escape < > &, which the source does not.
func pythonJSON(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return "{}"
	}
	var b strings.Builder
	inString, escaped := false, false
	for i := 0; i < len(s); i++ {
		c := s[i]
		b.WriteByte(c)
		if inString {
			switch {
			case escaped:
				escaped = false
			case c == '\\':
				escaped = true
			case c == '"':
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			continue
		}
		if (c == ',' || c == ':') && i+1 < len(s) && s[i+1] != ' ' {
			b.WriteByte(' ')
		}
	}
	return b.String()
}
