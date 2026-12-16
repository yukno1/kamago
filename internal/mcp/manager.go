package mcp

import (
	"context"
	"log/slog"
	"sync"

	"kama/internal/config"
	"kama/internal/tools"
)

// Manager mirrors McpServerManager: start all configured servers, discover
// tools, and expose them to each run's registry. A failing server is logged
// and skipped so the daemon still starts (server.py:20-33).
type Manager struct {
	clients map[string]*Client
	tools   []*Tool
	logger  *slog.Logger
	mu      sync.Mutex
}

func NewManager() *Manager { return &Manager{clients: map[string]*Client{}} }

// SetLogger attaches a logger so shutdown errors are observable.
func (m *Manager) SetLogger(logger *slog.Logger) { m.logger = logger }

// StartAll connects each server in order and discovers its tools.
func (m *Manager) StartAll(ctx context.Context, servers []config.McpServerConfig, logger *slog.Logger) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cfg := range servers {
		func() {
			defer func() {
				if r := recover(); r != nil && logger != nil {
					logger.Error("mcp: server panic, skipping", "server", cfg.Name, "panic", r)
				}
			}()
			var client *Client
			var err error
			switch cfg.Transport {
			case "stdio":
				client, err = ConnectStdio(ctx, cfg.Command, cfg.Args, cfg.Env, logger)
			case "tcp":
				client, err = ConnectTCP(ctx, cfg.Host, cfg.Port, logger)
			default:
				err = errUnknownTransport(cfg.Transport)
			}
			if err != nil {
				if logger != nil {
					logger.Warn("mcp: server failed to start, skipping", "server", cfg.Name, "error", err)
				}
				return
			}
			defs, err := client.ListTools(ctx)
			if err != nil {
				_ = client.Close()
				if logger != nil {
					logger.Warn("mcp: tool discovery failed, skipping", "server", cfg.Name, "error", err)
				}
				return
			}
			for _, def := range defs {
				m.tools = append(m.tools, NewTool(client, cfg.Name, def))
			}
			m.clients[cfg.Name] = client
			if logger != nil {
				logger.Info("mcp: server connected", "server", cfg.Name, "tools", len(defs))
			}
		}()
	}
}

// Tools returns a snapshot of discovered tools (get_tools parity).
func (m *Manager) Tools() []tools.Tool {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]tools.Tool, 0, len(m.tools))
	for _, t := range m.tools {
		out = append(out, t)
	}
	return out
}

// StopAll closes every connection and clears the registry.
func (m *Manager) StopAll() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for name, client := range m.clients {
		if err := client.Close(); err != nil && m.logger != nil {
			m.logger.Warn("mcp: error closing server", "server", name, "error", err)
		}
		delete(m.clients, name)
	}
	m.tools = nil
}

type errUnknownTransport string

func (e errUnknownTransport) Error() string {
	return "mcp: unknown transport '" + string(e) + "'"
}
