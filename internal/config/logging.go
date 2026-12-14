package config

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"gopkg.in/natefinch/lumberjack.v2"
)

// NewLogger replicates core/logging_setup.py: stderr always, optional rotating
// file, text template level=... ts=... source=... msg="...", and D9's valid
// JSON output when format == "json".
func NewLogger(cfg *Config) (*slog.Logger, io.Closer, error) {
	level, ok := parseLevel(cfg.Logging.Level)
	if !ok {
		level = slog.LevelInfo
	}
	var writers []io.Writer = []io.Writer{os.Stderr}
	var closer io.Closer
	if cfg.Logging.File != "" {
		path := expandHome(cfg.Logging.File, mustHome())
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return nil, nil, err
		}
		fw := &lumberjack.Logger{
			Filename:   path,
			MaxSize:    10, // MiB
			MaxBackups: 5,
		}
		writers = append(writers, fw)
		closer = fw
	}
	h := &formatHandler{
		mu: &sync.Mutex{},
		state: &handlerState{
			level:  level,
			format: cfg.Logging.Format,
			w:      io.MultiWriter(writers...),
		},
	}
	return slog.New(h), closer, nil
}

func mustHome() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

func parseLevel(s string) (slog.Level, bool) {
	switch strings.ToUpper(s) {
	case "DEBUG":
		return slog.LevelDebug, true
	case "INFO":
		return slog.LevelInfo, true
	case "WARN", "WARNING":
		return slog.LevelWarn, true
	case "ERROR":
		return slog.LevelError, true
	case "CRITICAL", "FATAL":
		return slog.Level(12), true
	case "NOTSET":
		return slog.Level(-100), true
	default:
		return slog.LevelInfo, false
	}
}

func levelName(l slog.Level) string {
	switch {
	case l >= 12:
		return "CRITICAL"
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARNING"
	case l >= slog.LevelInfo:
		return "INFO"
	default:
		return "DEBUG"
	}
}

// handlerState holds the shared, immutable-after-construction state. WithAttrs
// and WithGroup build a new handler view without copying the mutex.
type handlerState struct {
	level  slog.Level
	format string
	w      io.Writer
	attrs  []slog.Attr
	groups []string
}

type formatHandler struct {
	mu    *sync.Mutex
	state *handlerState
}

func (h *formatHandler) Enabled(_ context.Context, l slog.Level) bool { return l >= h.state.level }

func (h *formatHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	state := *h.state
	state.attrs = append(append([]slog.Attr{}, h.state.attrs...), attrs...)
	return &formatHandler{mu: h.mu, state: &state}
}

func (h *formatHandler) WithGroup(name string) slog.Handler {
	state := *h.state
	state.groups = append(append([]string{}, h.state.groups...), name)
	return &formatHandler{mu: h.mu, state: &state}
}

func (h *formatHandler) attrValue(key string) string {
	for i := len(h.state.attrs) - 1; i >= 0; i-- {
		if h.state.attrs[i].Key == key {
			return h.state.attrs[i].Value.String()
		}
	}
	return ""
}

func (h *formatHandler) Handle(_ context.Context, r slog.Record) error {
	source := h.attrValue("source")
	if source == "" {
		source = "kama"
	}
	ts := r.Time.Local().Format("2006-01-02T15:04:05")
	level := levelName(r.Level)
	var line string
	if h.state.format == "json" {
		// D9: emit valid JSON instead of Python's unescaped string template.
		obj := struct {
			Level  string `json:"level"`
			TS     string `json:"ts"`
			Source string `json:"source"`
			Msg    string `json:"msg"`
		}{Level: level, TS: ts, Source: source, Msg: r.Message}
		raw, err := json.Marshal(obj)
		if err != nil {
			return err
		}
		line = string(raw)
	} else {
		line = fmt.Sprintf("level=%s ts=%s source=%s msg=%q", level, ts, source, r.Message)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, err := fmt.Fprintln(h.state.w, line)
	return err
}
