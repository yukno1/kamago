// Package app assembles the daemon: config+logging → trace → Bus →
// broadcaster → server with core.ping and event.subscribe → signal wait →
// shutdown. Assembly order mirrors core/app.py:209-292.
package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"kama/internal/agent"
	"kama/internal/agents"
	"kama/internal/builtin"
	"kama/internal/compact"
	"kama/internal/config"
	"kama/internal/eventbus"
	"kama/internal/llm"
	"kama/internal/mcp"
	"kama/internal/permission"
	"kama/internal/protocol"
	"kama/internal/session"
	"kama/internal/skills"
	"kama/internal/subagent"
	"kama/internal/task"
	"kama/internal/trace"
	"kama/internal/transport"
)

type App struct {
	cfg     *config.Config
	log     *slog.Logger
	bus     *eventbus.Bus
	trace   *trace.Writer
	bcast   *transport.Broadcaster
	server  *transport.SocketServer
	started time.Time
	version string

	sessions        *session.Manager
	permission      *permission.Manager
	mcpManager      *mcp.Manager
	subTasks        *subagent.BackgroundTaskRegistry
	runCtx          context.Context
	runCancel       context.CancelFunc
	runWG           sync.WaitGroup
	providerFactory func() (llm.Provider, error)
}

// Option customizes App construction. DataDir overrides the default
// ~/.kama root for sessions and policy; production leaves it empty.
type Option func(*appOptions)

type appOptions struct{ dataDir string }

// WithDataDir redirects session storage and the policy file. Tests use it to
// stay hermetic instead of writing into the user's real ~/.kama directory.
func WithDataDir(dir string) Option {
	return func(o *appOptions) { o.dataDir = dir }
}

// New builds the daemon graph without starting the listener.
func New(cfg *config.Config, version string, opts ...Option) (*App, error) {
	o := &appOptions{}
	for _, apply := range opts {
		apply(o)
	}
	dataDir := o.dataDir
	if dataDir == "" {
		dataDir = expandHome("~/.kama")
	}

	log, logCloser, err := config.NewLogger(cfg)
	if err != nil {
		return nil, err
	}
	_ = logCloser // owned for process lifetime

	a := &App{cfg: cfg, log: log, started: time.Now(), version: version}

	// Trace writer, then trace event subscriber (source app.py:218 before :232).
	tracePath := expandHome(cfg.Trace.File)
	if !cfg.Trace.Enabled {
		tracePath = os.DevNull
	}
	a.trace = trace.NewWriter(tracePath)
	if err := a.trace.Start(); err != nil {
		return nil, err
	}
	a.bus = eventbus.New(log)

	if cfg.Trace.Enabled {
		a.bus.Subscribe(func(ev protocol.Event) {
			data, _ := json.Marshal(ev.AsMap())
			runID := ev.RunID()
			a.trace.Emit(trace.Record{
				Ts:        protocol.NowISO(),
				Direction: trace.Core,
				Layer:     trace.LayerEvent,
				Kind:      trace.KindEvent,
				RunID:     stringPtrOrNil(runID),
				Data:      data,
			})
		})
	}

	a.bcast = transport.NewBroadcaster(a.trace)
	a.bus.Subscribe(func(ev protocol.Event) { a.bcast.Handle(ev) })

	addr := fmt.Sprintf("%s:%d", cfg.Host, cfg.Port)
	a.server = transport.NewServer(cfg.Host, cfg.Port, a.bcast, a.trace)
	a.server.Register(protocol.MethodPing, a.pingHandler)
	a.server.Register(protocol.MethodSubscribe, a.subscribeHandler)

	// P4 wiring. The provider is a lazy factory: New() must stay usable
	// without ANTHROPIC_API_KEY (existing app tests rely on that).
	a.runCtx, a.runCancel = context.WithCancel(context.Background())
	a.permission = permission.NewManager(nil, filepath.Join(dataDir, "policy.toml"),
		time.Duration(cfg.Permission.TimeoutS*float64(time.Second)))
	a.providerFactory = func() (llm.Provider, error) {
		return llm.NewAnthropicProvider(cfg.LLM.DefaultModel, nil, "", nil)
	}
	store, err := session.NewStore(filepath.Join(dataDir, "sessions"))
	if err != nil {
		return nil, err
	}
	taskFactory := func(dir string) (builtin.TaskStore, error) { return task.NewManager(dir) }

	// P5 wiring. Loaders read from the daemon's cwd and the injected dataDir as
	// home, keeping tests hermetic and matching the source's three-tier search.
	skillLoader := skills.New(dataDir, "")
	profileLoader := agents.New(dataDir, "")
	subTasks := subagent.NewRegistry()
	a.subTasks = subTasks
	a.mcpManager = mcp.NewManager()
	a.mcpManager.SetLogger(log)
	childRunner := &agent.SubagentRunner{
		ProviderFactory: func() (llm.Provider, error) { return a.providerFactory() },
		Config:          cfg, Trace: a.trace, Logger: log,
	}
	runner := &agent.Runner{
		Config: cfg, Bus: a.bus,
		ProviderFactory: func() (llm.Provider, error) { return a.providerFactory() },
		RunsDir:         "runs", Trace: a.trace, Checker: a.permission, Logger: log,
		CompactorFactory: func(sid, dir string) agent.Compactor {
			return &compact.Compactor{Bus: a.bus, SessionDir: dir, SessionID: sid, Logger: log}
		},
		SubagentRunner: childRunner, SubagentTasks: subTasks,
		ProfileLoader: profileLoader, TaskStoreFactory: taskFactory,
		MCPTools: a.mcpManager.Tools,
	}
	a.sessions = session.NewManager(session.Deps{
		Store: store, Runner: runner, Bus: a.bus,
		ProviderFactory:  func() (llm.Provider, error) { return a.providerFactory() },
		CancelSession:    a.permission.CancelSession,
		TaskStoreFactory: taskFactory,
		SkillResolver:    &skillResolverAdapter{loader: skillLoader},
	})

	a.server.Register(protocol.MethodAgentRun, a.agentRunHandler)
	a.server.Register(protocol.MethodSessionCreate, a.sessionCreateHandler)
	a.server.Register(protocol.MethodSessionSend, a.sessionSendHandler)
	a.server.Register(protocol.MethodSessionHistory, a.sessionHistoryHandler)
	a.server.Register(protocol.MethodSessionClose, a.sessionCloseHandler)
	a.server.Register(protocol.MethodSessionCompact, a.sessionCompactHandler)
	a.server.Register(protocol.MethodPermRespond, a.permissionRespondHandler)

	a.log.Info("daemon assembled", slog.String("source", "kama.app"), slog.String("addr", addr))
	return a, nil
}

// Run starts the server and blocks until a termination signal or context cancel.
func (a *App) Run(ctx context.Context) error {
	// MCP servers start BEFORE the listener (plan §5.1 step 6).
	a.mcpManager.StartAll(ctx, a.cfg.MCP.Servers, a.log)
	if err := a.server.Start(); err != nil {
		a.mcpManager.StopAll()
		return err
	}
	a.log.Info("core listening", slog.String("source", "kama.app"),
		slog.String("addr", fmt.Sprintf("%s:%d", a.cfg.Host, a.cfg.Port)))

	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	<-sigCtx.Done()
	return a.Stop()
}

func (a *App) Stop() error {
	if a.runCancel != nil {
		a.runCancel()
	}
	// Cancel background subagents before draining: they are intentionally
	// detached from the request ctx and only stop via this registry.
	if a.subTasks != nil {
		a.subTasks.CancelAll()
	}
	// Stop the listener before waiting on runWG: agentRunHandler calls
	// runWG.Add(1) from a request goroutine, so accepting requests while
	// Wait() is in flight would race Add against Wait (possible negative-
	// counter panic or an escaped run). server.Stop drains in-flight
	// handlers first, after which no new Add can occur.
	err := a.server.Stop()
	a.runWG.Wait()
	a.mcpManager.StopAll()
	a.trace.Stop()
	return err
}

// skillResolverAdapter maps the skills loader to the consumer-side interface
// declared by session, keeping the session package independent of the loader.
type skillResolverAdapter struct{ loader *skills.Loader }

func (a *skillResolverAdapter) Resolve(name string) *session.ResolvedSkill {
	s := a.loader.Resolve(name)
	if s == nil {
		return nil
	}
	return &session.ResolvedSkill{Template: s.Template, AllowedTools: s.AllowedTools}
}

func (a *App) pingHandler(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	cmd, err := protocol.DecodeCommand(protocol.MethodPing, params)
	if err != nil {
		return nil, err
	}
	_ = cmd.(protocol.PingParams) // handler is permissive; client field is informational
	result := protocol.PongResult{
		ServerVersion: a.version,
		UptimeMS:      time.Since(a.started).Milliseconds(),
		ReceivedAt:    protocol.NowISO(),
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func (a *App) subscribeHandler(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
	decoded, err := protocol.DecodeCommand(protocol.MethodSubscribe, params)
	if err != nil {
		return nil, err
	}
	cmd := decoded.(protocol.SubscribeParams)
	conn, ok := transport.ConnectionFromContext(ctx)
	if !ok {
		return nil, &protocol.HandlerError{
			Code:    protocol.InternalError,
			Message: "no connection in context",
		}
	}
	replayed := 0
	if cmd.ReplayFromRun != nil {
		home, err := os.UserHomeDir()
		if err != nil {
			home = ""
		}
		work, err := os.Getwd()
		if err != nil {
			work = "."
		}
		// Replay happens BEFORE subscription registration, preserving the
		// source's small event-loss window (app.py:158-206).
		replayed = transport.ReplayEvents(conn, *cmd.ReplayFromRun, cmd.Topics, home, work)
	}
	subID := a.bcast.Subscribe(conn, cmd.Topics, cmd.Scope)
	result := protocol.SubscribeResult{SubscriptionID: subID, ReplayedCount: replayed}
	raw, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return raw, nil
}

func stringPtrOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func expandHome(p string) string {
	if p == "~" {
		home, _ := os.UserHomeDir()
		return home
	}
	if len(p) >= 2 && p[:2] == "~/" {
		home, _ := os.UserHomeDir()
		return home + string(os.PathSeparator) + p[2:]
	}
	return p
}
