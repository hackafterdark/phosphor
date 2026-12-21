// Package app wires together services, coordinates agents, and manages
// application lifecycle.
package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/pkg/catwalk"
	"charm.land/fantasy"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/charmtone"
	"github.com/charmbracelet/x/term"
	"github.com/hackafterdark/phosphor/internal/clipboard"
	"github.com/hackafterdark/phosphor/internal/format"
	"github.com/hackafterdark/phosphor/internal/lock"
	"github.com/hackafterdark/phosphor/internal/log"
	"github.com/hackafterdark/phosphor/internal/memory"
	memorytools "github.com/hackafterdark/phosphor/internal/memory/tools"
	"github.com/hackafterdark/phosphor/internal/ui/anim"
	"github.com/hackafterdark/phosphor/internal/ui/styles"
	"github.com/hackafterdark/phosphor/internal/update"
	"github.com/hackafterdark/phosphor/internal/version"
	"github.com/hackafterdark/phosphor/internal/workspaceindex"
	"github.com/hackafterdark/phosphor/pkg/agent"
	"github.com/hackafterdark/phosphor/pkg/agent/notify"
	"github.com/hackafterdark/phosphor/pkg/agent/parser"
	"github.com/hackafterdark/phosphor/pkg/agent/tools/mcp"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/db"
	"github.com/hackafterdark/phosphor/pkg/filetracker"
	"github.com/hackafterdark/phosphor/pkg/goal"
	"github.com/hackafterdark/phosphor/pkg/history"
	"github.com/hackafterdark/phosphor/pkg/lsp"
	"github.com/hackafterdark/phosphor/pkg/message"
	"github.com/hackafterdark/phosphor/pkg/otel"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/pubsub"
	"github.com/hackafterdark/phosphor/pkg/sandbox"
	"github.com/hackafterdark/phosphor/pkg/session"
	"github.com/hackafterdark/phosphor/pkg/shell"
	"github.com/hackafterdark/phosphor/pkg/skills"
)

// UpdateAvailableMsg is sent when a new version is available.
type UpdateAvailableMsg struct {
	CurrentVersion string
	LatestVersion  string
	IsDevelopment  bool
}

type App struct {
	Sessions    session.Service
	Messages    message.Service
	History     history.Service
	Permissions permission.Service
	FileTracker filetracker.Service
	GoalService goal.Service
	GoalRuntime *goal.Runtime

	AgentCoordinator agent.Coordinator

	LSPManager *lsp.Manager

	Skills *skills.Manager

	SymbolIndex   *workspaceindex.Store
	SymbolWatcher *workspaceindex.Watcher
	indexBuildWG  sync.WaitGroup // tracks background workspace index build

	// MemoryIndex is the long-lived handle over the derived memory index, kept open
	// so the vault watcher can keep it current while the app runs. Every read path
	// also re-checks staleness, so it is an accelerator and not a correctness
	// dependency. MemoryWatcher is the debounced fsnotify watcher over the vaults.
	MemoryIndex   *memory.Store
	MemoryWatcher *memory.Watcher
	memoryOnce    sync.Once // guards the one-time release of the handles above

	config *config.ConfigStore

	serviceEventsWG *sync.WaitGroup
	eventsCtx       context.Context
	events          *pubsub.Broker[tea.Msg]
	tuiWG           *sync.WaitGroup

	// global context and cleanup functions
	globalCtx          context.Context
	cleanupFuncs       []func(context.Context) error
	agentNotifications *pubsub.Broker[notify.Notification]
	// runCompletions is the authoritative per-run completion signal,
	// emitted once per top-level agent turn after all message
	// updates have been flushed. Bridged into app.events so SSE
	// subscribers (notably `phosphor run` in client/server mode) can
	// drive their exit on a deterministic, payload-bearing event
	// instead of guessing from message finish parts.
	runCompletions *pubsub.Broker[notify.RunComplete]
}

// New initializes a new application instance. skillsMgr carries the
// per-workspace skill discovery results computed by the caller; the
// caller is responsible for constructing it (typically via
// skills.NewManager + skills.DiscoverFromConfig).
func New(ctx context.Context, conn *sql.DB, store *config.ConfigStore, skillsMgr *skills.Manager) (*App, error) {
	q := db.New(conn)
	sessions := session.NewService(q, conn)
	messages := message.NewService(q)
	files := history.NewService(q, conn)
	goalService := goal.NewService(q, conn)
	cfg := store.Config()
	skipPermissionsRequests := store.Overrides().SkipPermissionRequests
	var permOpts []permission.Option
	if cfg.Security != nil && cfg.Security.DisableYolo != nil && *cfg.Security.DisableYolo {
		permOpts = append(permOpts, permission.WithYoloDisabled())
		if skipPermissionsRequests {
			slog.Warn("Yolo mode pinned off by security.disable_yolo; permission prompts will be shown")
		}
		// Keep the override honest so status displays (phosphor_info) and
		// workspace introspection report the enforced state, not the request.
		store.Overrides().SkipPermissionRequests = false
		skipPermissionsRequests = false
	}
	var allowedTools []string
	var allowCommands []string
	if cfg.Permissions != nil && cfg.Permissions.AllowedTools != nil {
		allowedTools = cfg.Permissions.AllowedTools
	}
	if cfg.Permissions != nil && cfg.Permissions.AllowCommands != nil {
		allowCommands = cfg.Permissions.AllowCommands
	}

	app := &App{
		Sessions:    sessions,
		Messages:    messages,
		History:     files,
		Permissions: permission.NewPermissionService(store.WorkingDir(), skipPermissionsRequests, allowedTools, allowCommands, permOpts...),
		FileTracker: filetracker.NewService(q),
		GoalService: goalService,
		LSPManager:  lsp.NewManager(store),
		Skills:      skillsMgr,

		globalCtx: ctx,

		config: store,

		events:             pubsub.NewBroker[tea.Msg](),
		serviceEventsWG:    &sync.WaitGroup{},
		tuiWG:              &sync.WaitGroup{},
		agentNotifications: pubsub.NewBroker[notify.Notification](),
		runCompletions:     pubsub.NewBroker[notify.RunComplete](),
	}

	// Pre-apply sandbox container ACEs in the background so the first
	// sandboxed bash command does not pay the kernel-side subtree
	// crawl while the user waits (on large trees it runs for minutes
	// and the command appears to hang). Grants are additive and are
	// revoked at shutdown by CleanupContainerGrants like any others.
	sandbox.PreWarm(cfg.Tools.Bash.BashSandboxMode(), store.WorkingDir(), cfg.Tools.Bash.BashSandboxLimits())
	if warn := cfg.Tools.Bash.BashSandboxLimits().WarnIfProcsCapTight(); warn != "" {
		slog.Warn(warn)
	}

	// Claim an instance lease in the data directory. Windows teardown
	// consults leases before revoking the workspace's shared container
	// ACEs, so a second instance's exit cannot strip file access from
	// this one's confined children mid-run. The lease is released at
	// shutdown, just before the ACE teardown decision.
	if err := sandbox.RegisterInstanceLease(cfg.Options.DataDirectory); err != nil {
		slog.Warn("Failed to register sandbox instance lease", "error", err)
	}

	// Initialize the workspace symbol index store.
	indexStore, err := workspaceindex.NewStore(store.WorkingDir())
	if err != nil {
		slog.Warn("Failed to initialize workspace index", "error", err)
	} else {
		app.SymbolIndex = indexStore
		app.cleanupFuncs = append(
			app.cleanupFuncs,
			func(context.Context) error {
				app.indexBuildWG.Wait()
				return indexStore.Close()
			},
		)

		if cfg.WorkspaceSearch != nil && cfg.WorkspaceSearch.FullText != nil && cfg.WorkspaceSearch.FullText.AutoIndexEnabled() {
			wi := cfg.WorkspaceSearch.FullText
			debounceMs := wi.DebounceMs
			if debounceMs == 0 {
				debounceMs = 2000
			}
			watcher := workspaceindex.NewWatcher(indexStore, store.WorkingDir(), wi.ExcludePatterns, debounceMs)
			watcher.SetIndexDocuments(wi.IndexDocumentsEnabled())
			if err := watcher.Start(); err != nil {
				slog.Warn("Failed to start workspace index watcher", "error", err)
			} else {
				app.SymbolWatcher = watcher
				app.cleanupFuncs = append(
					app.cleanupFuncs,
					func(context.Context) error {
						watcher.Stop()
						return nil
					},
				)
			}
		}

		// Build the initial workspace index in the background. A failure to
		// take the lock (another process is building) must only skip this
		// build, never abort the rest of app initialization.
		if wi := cfg.WorkspaceSearch.FullText; wi != nil && wi.Enabled {
			lockPath := filepath.Join(store.WorkingDir(), ".phosphor", "workspace_index.lock")
			release, lockErr := lock.TryFile(lockPath)
			if lockErr != nil {
				slog.Warn("Another process is building the workspace index; skipping the background build", "error", lockErr)
			} else {
				// Build on a cancellable context so exiting never waits
				// on the indexer: the shutdown cleanup cancels the
				// build, the indexer unwinds cooperatively, and the
				// join below bounds the wait that replaced the base
				// cleanup's unconditional indexBuildWG.Wait() — which
				// used to park shutdown for as long as the background
				// build ran.
				indexCtx, cancelIndex := context.WithCancel(ctx)
				app.cleanupFuncs = append(app.cleanupFuncs, func(context.Context) error {
					cancelIndex()
					// Join the unwinding build: its handles (index
					// store, lock file) must be released before
					// shutdown returns, or the process exits with
					// them open and Windows cleanup races them.
					// Cancellation makes this wait bounded.
					app.indexBuildWG.Wait()
					return nil
				})
				app.indexBuildWG.Go(func() {
					defer release()
					defer cancelIndex()
					indexer := workspaceindex.NewIndexer(indexStore, wi.MaxFileSize)
					indexer.SetLimits(wi.MaxConcurrent, wi.YieldEvery)
					indexer.SetIndexDocuments(wi.IndexDocumentsEnabled())
					if err := indexer.IndexWorkspace(indexCtx, store.WorkingDir(), wi.ExcludePatterns); err != nil {
						slog.Warn("Failed to build workspace index", "error", err)
					} else {
						files, _ := indexStore.CountFiles(ctx)
						symbols, _ := indexStore.CountSymbols(ctx)
						docs, _ := indexStore.CountDocs(ctx)
						slog.Info("Workspace index built", "files", files, "symbols", symbols, "docs", docs)
					}
				})
			}
		}
	}

	app.setupEvents()

	// Bring the memory vault up beside the code index. The markdown is the source of
	// truth and memory.db is derived from it, so this block only warms the index and
	// keeps it current while a human may be editing the same files in Obsidian. Any
	// failure here degrades to "memory reads rescan on demand", never to a broken
	// session, which is why none of it is allowed to abort startup.
	if memorytools.Enabled(store) {
		if err := memory.EnsureVault(store.WorkingDir()); err != nil {
			slog.Warn("Failed to create the memory vault; memory is off this session", "error", err)
		} else if memStore, err := memory.Open(memory.OpenOptions{
			WorkspaceDir: store.WorkingDir(),
			Settings:     memorytools.Settings(store),
			Shared:       true,
		}); err != nil {
			slog.Warn("Failed to open the memory index; reads will rescan when used", "error", err)
		} else {
			app.MemoryIndex = memStore
			// Seed the project vocabulary once per process, off the startup path. It
			// used to ride memory.Open, but the memory tools open a store per call and
			// seeding takes a write transaction on the file the watcher indexes, which
			// put a contended SQLite lock in front of every memory read. Bounded by a
			// timeout so a busy index can never hold the app up, and cancelled on
			// shutdown so it cannot outlive the vault handles it writes to.
			seedCtx, cancelSeed := context.WithCancel(context.Background())
			var seedWG sync.WaitGroup
			seedWG.Add(1)
			app.cleanupFuncs = append(app.cleanupFuncs, func(context.Context) error {
				cancelSeed()
				// Drain the seeding goroutine before releasing the
				// vault handles: sql.DB keeps an in-flight
				// connection (and its file handle) open until the
				// query returns, so closing the index concurrently
				// would strand the seed's handle past shutdown.
				seedWG.Wait()
				return app.CloseMemory()
			})
			go func() {
				defer seedWG.Done()
				defer cancelSeed()
				seedCtx, timeout := context.WithTimeout(seedCtx, 15*time.Second)
				defer timeout()
				if _, err := memStore.SeedVocabulary(seedCtx, store.WorkingDir()); err != nil && seedCtx.Err() == nil {
					slog.Warn("Failed to seed the project memory vocabulary", "error", err)
				}
			}()
			if cfg.Memory.AutoIndexEnabled() {
				if watcher, err := memory.NewWatcher(memStore); err != nil {
					slog.Debug("Memory vault watcher unavailable; reads still rescan", "error", err)
				} else if err := watcher.Start(ctx); err != nil {
					slog.Warn("Failed to start the memory vault watcher", "error", err)
					_ = watcher.Stop()
				} else {
					app.MemoryWatcher = watcher
				}
			}
		}
	}

	// Initialize clipboard support. This is best-effort; if it fails
	// (e.g., headless environment), clipboard operations will return nil.
	if err := clipboard.Init(); err != nil {
		slog.Warn("Clipboard initialization failed", "error", err)
	}

	// Check for updates in the background.
	go app.checkForUpdates(ctx)

	go mcp.Initialize(ctx, app.Permissions, store)

	// Release the shared database connection on shutdown. The pool
	// closes the underlying *sql.DB when the last reference is released.
	if !store.Overrides().SkipDBRelease {
		dataDir := cfg.Options.DataDirectory
		app.cleanupFuncs = append(
			app.cleanupFuncs,
			func(context.Context) error { return db.Release(dataDir) },
		)
	}
	app.cleanupFuncs = append(
		app.cleanupFuncs,
		func(ctx context.Context) error { return mcp.Close(ctx) },
		func(context.Context) error {
			parser.CloseWatcher()
			return nil
		},
	)

	// Initialize OpenTelemetry tracing and metrics if configured.
	if cfg.Observability != nil {
		if shutdown, err := otel.Init(ctx, *cfg.Observability); err != nil {
			slog.Warn("Failed to initialize otel tracing", "error", err)
		} else {
			app.cleanupFuncs = append(app.cleanupFuncs, shutdown)
		}
		if shutdown, err := otel.InitMetrics(*cfg.Observability); err != nil {
			slog.Warn("Failed to initialize otel metrics", "error", err)
		} else {
			app.cleanupFuncs = append(app.cleanupFuncs, shutdown)
		}
	}

	// TODO: remove the concept of agent config, most likely.
	if !cfg.IsConfigured() {
		slog.Warn("No agent configuration found")
		return app, nil
	}
	if err := app.InitSystemAgent(ctx); err != nil {
		return nil, fmt.Errorf("failed to initialize system agent: %w", err)
	}

	// Set up callback for LSP state updates.
	app.LSPManager.SetCallback(func(name string, client *lsp.Client) {
		if client == nil {
			updateLSPState(name, lsp.StateUnstarted, nil, nil, 0)
			return
		}
		client.SetDiagnosticsCallback(updateLSPDiagnostics)
		updateLSPState(name, client.GetServerState(), nil, client, 0)
	})
	go app.LSPManager.TrackConfigured()

	return app, nil
}

// Config returns the pure-data configuration.
func (app *App) Config() *config.Config {
	return app.config.Config()
}

// Store returns the config store.
func (app *App) Store() *config.ConfigStore {
	return app.config
}

// Events returns a per-caller subscription channel for application events.
// Each caller receives its own channel; all callers receive every event.
func (app *App) Events(ctx context.Context) <-chan pubsub.Event[tea.Msg] {
	return app.events.Subscribe(ctx)
}

// SendEvent publishes a message to all event subscribers.
func (app *App) SendEvent(msg tea.Msg) {
	app.events.Publish(pubsub.UpdatedEvent, msg)
}

// AgentNotifications returns the broker for agent notification events.
func (app *App) AgentNotifications() *pubsub.Broker[notify.Notification] {
	return app.agentNotifications
}

// RunCompletions returns the broker for the authoritative per-run
// terminal RunComplete events. The dispatcher (backend.runAgent) uses
// it to emit a reliable terminal event when a run fails before the
// coordinator could publish one of its own.
func (app *App) RunCompletions() *pubsub.Broker[notify.RunComplete] {
	return app.runCompletions
}

// resolveSession resolves which session to use for a non-interactive run
// If continueSessionID is set, it looks up that session by ID
// If useLast is set, it returns the most recently updated top-level session
// Otherwise, it creates a new session
func (app *App) resolveSession(ctx context.Context, continueSessionID string, useLast bool) (session.Session, error) {
	switch {
	case continueSessionID != "":
		if app.Sessions.IsAgentToolSession(continueSessionID) {
			return session.Session{}, fmt.Errorf("cannot continue an agent tool session: %s", continueSessionID)
		}
		sess, err := app.Sessions.Get(ctx, continueSessionID)
		if err != nil {
			return session.Session{}, fmt.Errorf("session not found: %s", continueSessionID)
		}
		if sess.ParentSessionID != "" {
			return session.Session{}, fmt.Errorf("cannot continue a child session: %s", continueSessionID)
		}
		return sess, nil

	case useLast:
		sess, err := app.Sessions.GetLast(ctx)
		if err != nil {
			return session.Session{}, fmt.Errorf("no sessions found to continue")
		}
		return sess, nil

	default:
		return app.Sessions.Create(ctx, agent.DefaultSessionName)
	}
}

// RunNonInteractive runs the application in non-interactive mode with the
// given prompt, printing to stdout.
func (app *App) RunNonInteractive(ctx context.Context, output io.Writer, prompt, largeModel, smallModel string, hideSpinner bool, continueSessionID string, useLast bool) error {
	slog.Info("Running in non-interactive mode")

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if largeModel != "" || smallModel != "" {
		if err := app.overrideModelsForNonInteractive(ctx, largeModel, smallModel); err != nil {
			return fmt.Errorf("failed to override models: %w", err)
		}
	}

	var (
		spinner   *format.Spinner
		stdoutTTY bool
		stderrTTY bool
		stdinTTY  bool
		progress  bool
	)

	if f, ok := output.(*os.File); ok {
		stdoutTTY = term.IsTerminal(f.Fd())
	}
	stderrTTY = term.IsTerminal(os.Stderr.Fd())
	stdinTTY = term.IsTerminal(os.Stdin.Fd())
	progress = app.config.Config().Options.Progress == nil || *app.config.Config().Options.Progress

	if !hideSpinner && stderrTTY {
		var themeOpt string
		if app.config.Config().Options != nil && app.config.Config().Options.TUI != nil {
			themeOpt = app.config.Config().Options.TUI.Theme
		}
		t := styles.Theme(themeOpt, app.config.Config().Models[config.SelectedModelTypeLarge].Provider, app.config.WorkingDir())

		// Detect background color to set the appropriate color for the
		// spinner's 'Generating...' text. Without this, that text would be
		// unreadable in light terminals.
		hasDarkBG := true
		if f, ok := output.(*os.File); ok && stdinTTY && stdoutTTY {
			hasDarkBG = lipgloss.HasDarkBackground(os.Stdin, f)
		}
		defaultFG := lipgloss.LightDark(hasDarkBG)(charmtone.Pepper, t.WorkingLabelColor)

		spinner = format.NewSpinner(ctx, cancel, anim.Settings{
			Size:        10,
			Label:       "Generating",
			LabelColor:  defaultFG,
			GradColorA:  t.WorkingGradFromColor,
			GradColorB:  t.WorkingGradToColor,
			CycleColors: true,
		})
		spinner.Start()
	}

	// Helper function to stop spinner once.
	stopSpinner := func() {
		if !hideSpinner && spinner != nil {
			spinner.Stop()
			spinner = nil
		}
	}

	// Wait for MCP initialization to complete before reading MCP tools.
	if err := mcp.WaitForInit(ctx); err != nil {
		return fmt.Errorf("failed to wait for MCP initialization: %w", err)
	}

	// force update of agent models before running so mcp tools are loaded
	app.AgentCoordinator.UpdateModels(ctx)

	defer stopSpinner()

	sess, err := app.resolveSession(ctx, continueSessionID, useLast)
	if err != nil {
		return fmt.Errorf("failed to create session for non-interactive mode: %w", err)
	}

	if continueSessionID != "" || useLast {
		slog.Info("Continuing session for non-interactive run", "session_id", sess.ID)
	} else {
		slog.Info("Created session for non-interactive run", "session_id", sess.ID)
	}

	// Automatically approve all permission requests for this non-interactive
	// session.
	app.Permissions.AutoApproveSession(sess.ID)
	// No UI or client subscribes to permission prompts here, so anything
	// that bypasses the shortcuts (sandbox escalation) must fail closed
	// instead of blocking forever on the prompt channel.
	app.Permissions.SetNonInteractive(true)

	type response struct {
		result *fantasy.AgentResult
		err    error
	}
	done := make(chan response, 1)

	go func(ctx context.Context, sessionID, prompt string) {
		result, err := app.AgentCoordinator.Run(ctx, sess.ID, prompt)
		if err != nil {
			done <- response{
				err: fmt.Errorf("failed to start agent processing stream: %w", err),
			}
			return
		}
		done <- response{
			result: result,
		}
	}(ctx, sess.ID, prompt)

	messageEvents := app.Messages.Subscribe(ctx)
	messageReadBytes := make(map[string]int)
	var printed bool

	defer func() {
		if progress && stderrTTY {
			_, _ = fmt.Fprintf(os.Stderr, ansi.ResetProgressBar)
		}

		// Always print a newline at the end. If output is a TTY this will
		// prevent the prompt from overwriting the last line of output.
		_, _ = fmt.Fprintln(output)
	}()

	for {
		if progress && stderrTTY {
			// HACK: Reinitialize the terminal progress bar on every iteration
			// so it doesn't get hidden by the terminal due to inactivity.
			_, _ = fmt.Fprintf(os.Stderr, ansi.SetIndeterminateProgressBar)
		}

		select {
		case result := <-done:
			stopSpinner()
			if result.err != nil {
				if errors.Is(result.err, context.Canceled) || errors.Is(result.err, agent.ErrRequestCancelled) {
					slog.Debug("Non-interactive: agent processing cancelled", "session_id", sess.ID)
					return nil
				}
				return fmt.Errorf("agent processing failed: %w", result.err)
			}
			// A loop-guard halt returns a nil error; the halt notice on
			// the assistant message is the failure signal. Report it as
			// a run failure so the process exits non-zero and the
			// reason reaches stdout/stderr.
			if msgs, listErr := app.Messages.List(ctx, sess.ID); listErr == nil {
				if notice := agent.LoopHaltNotice(msgs); notice != "" {
					return fmt.Errorf("agent run halted: %s", notice)
				}
			}
			return nil

		case event := <-messageEvents:
			msg := event.Payload
			if msg.SessionID == sess.ID && msg.Role == message.Assistant && len(msg.Parts) > 0 {
				stopSpinner()

				content := msg.Content().String()
				readBytes := messageReadBytes[msg.ID]

				if len(content) < readBytes {
					slog.Error("Non-interactive: message content is shorter than read bytes", "message_length", len(content), "read_bytes", readBytes)
					return fmt.Errorf("message content is shorter than read bytes: %d < %d", len(content), readBytes)
				}

				part := content[readBytes:]
				// Trim leading whitespace. Sometimes the LLM includes leading
				// formatting and intentation, which we don't want here.
				if readBytes == 0 {
					part = strings.TrimLeft(part, " \t")
				}
				// Ignore initial whitespace-only messages.
				if printed || strings.TrimSpace(part) != "" {
					printed = true
					fmt.Fprint(output, part)
				}
				messageReadBytes[msg.ID] = len(content)
			}

		case <-ctx.Done():
			stopSpinner()
			return ctx.Err()
		}
	}
}

func (app *App) UpdateAgentModel(ctx context.Context) error {
	if app.AgentCoordinator == nil {
		return fmt.Errorf("agent configuration is missing")
	}
	return app.AgentCoordinator.UpdateModels(ctx)
}

// overrideModelsForNonInteractive parses the model strings and temporarily
// overrides the model configurations, then rebuilds the agent.
// Format: "model-name" (searches all providers) or "provider/model-name".
// Model matching is case-insensitive.
// If largeModel is provided but smallModel is not, the small model defaults to
// the provider's default small model.
func (app *App) overrideModelsForNonInteractive(ctx context.Context, largeModel, smallModel string) error {
	providers := app.config.Config().Providers.Copy()

	largeMatches, smallMatches, err := findModels(providers, largeModel, smallModel)
	if err != nil {
		return err
	}

	var largeProviderID string

	// Override large model.
	if largeModel != "" {
		found, err := validateMatches(largeMatches, largeModel, "large")
		if err != nil {
			return err
		}
		largeProviderID = found.provider
		slog.Info("Overriding large model for non-interactive run", "provider", found.provider, "model", found.modelID)
		app.config.Config().Models[config.SelectedModelTypeLarge] = config.SelectedModel{
			Provider: found.provider,
			Model:    found.modelID,
		}
	}

	// Override small model.
	switch {
	case smallModel != "":
		found, err := validateMatches(smallMatches, smallModel, "small")
		if err != nil {
			return err
		}
		slog.Info("Overriding small model for non-interactive run", "provider", found.provider, "model", found.modelID)
		app.config.Config().Models[config.SelectedModelTypeSmall] = config.SelectedModel{
			Provider: found.provider,
			Model:    found.modelID,
		}

	case largeModel != "":
		// No small model specified, but large model was - use provider's default.
		smallCfg := app.GetDefaultSmallModel(largeProviderID)
		app.config.Config().Models[config.SelectedModelTypeSmall] = smallCfg
	}

	return app.AgentCoordinator.UpdateModels(ctx)
}

// GetDefaultSmallModel returns the default small model for the given
// provider. Falls back to the large model if no default is found.
func (app *App) GetDefaultSmallModel(providerID string) config.SelectedModel {
	cfg := app.config.Config()
	largeModelCfg := cfg.Models[config.SelectedModelTypeLarge]

	// Find the provider in the known providers list to get its default small model.
	knownProviders, _ := config.Providers(cfg)
	var knownProvider *catwalk.Provider
	for _, p := range knownProviders {
		if string(p.ID) == providerID {
			knownProvider = &p
			break
		}
	}

	// For unknown/local providers, use the large model as small.
	if knownProvider == nil {
		slog.Warn("Using large model as small model for unknown provider", "provider", providerID, "model", largeModelCfg.Model)
		return largeModelCfg
	}

	defaultSmallModelID := knownProvider.DefaultSmallModelID
	model := cfg.GetModel(providerID, defaultSmallModelID)
	if model == nil {
		slog.Warn("Default small model not found, using large model", "provider", providerID, "model", largeModelCfg.Model)
		return largeModelCfg
	}

	slog.Info("Using provider default small model", "provider", providerID, "model", defaultSmallModelID)
	return config.SelectedModel{
		Provider:        providerID,
		Model:           defaultSmallModelID,
		MaxTokens:       model.DefaultMaxTokens,
		ReasoningEffort: model.DefaultReasoningEffort,
	}
}

func (app *App) setupEvents() {
	ctx, cancel := context.WithCancel(app.globalCtx)
	app.eventsCtx = ctx
	setupSubscriber(ctx, app.serviceEventsWG, "sessions", app.Sessions.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "messages", app.Messages.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "permissions", app.Permissions.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "permissions-notifications", app.Permissions.SubscribeNotifications, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "history", app.History.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "goals", app.GoalService.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "agent-notifications", app.agentNotifications.Subscribe, app.events)
	setupSubscriberMustDeliver(ctx, app.serviceEventsWG, "run-completions", app.runCompletions.Subscribe, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "mcp", mcp.SubscribeEvents, app.events)
	setupSubscriber(ctx, app.serviceEventsWG, "lsp", SubscribeLSPEvents, app.events)
	if app.Skills != nil {
		setupSubscriber(ctx, app.serviceEventsWG, "skills", app.Skills.SubscribeEvents, app.events)
	}
	cleanupFunc := func(context.Context) error {
		cancel()
		app.serviceEventsWG.Wait()
		app.events.Shutdown()
		return nil
	}
	app.cleanupFuncs = append(app.cleanupFuncs, cleanupFunc)
}

func setupSubscriber[T any](
	ctx context.Context,
	wg *sync.WaitGroup,
	name string,
	subscriber func(context.Context) <-chan pubsub.Event[T],
	broker *pubsub.Broker[tea.Msg],
) {
	// Subscribe before the forwarder so a Publish can't race it and
	// hit zero subscribers.
	subCh := subscriber(ctx)
	wg.Go(func() {
		for {
			select {
			case event, ok := <-subCh:
				if !ok {
					slog.Debug("Subscription channel closed", "name", name)
					return
				}
				broker.Publish(pubsub.UpdatedEvent, tea.Msg(event))
			case <-ctx.Done():
				slog.Debug("Subscription cancelled", "name", name)
				return
			}
		}
	})
}

// setupSubscriberMustDeliver is the bounded-blocking fan-in variant of
// setupSubscriber: it re-publishes upstream events onto the shared
// app.events broker using PublishMustDeliver instead of Publish. Use
// this for terminal events that subscribers cannot tolerate losing —
// notably RunComplete, which is the authoritative end-of-run signal
// for `phosphor run`. A lossy fan-in here can drop the only terminal
// event and hang non-interactive clients waiting on it.
func setupSubscriberMustDeliver[T any](
	ctx context.Context,
	wg *sync.WaitGroup,
	name string,
	subscriber func(context.Context) <-chan pubsub.Event[T],
	broker *pubsub.Broker[tea.Msg],
) {
	// Subscribe before the forwarder so a Publish can't race it and
	// hit zero subscribers.
	subCh := subscriber(ctx)
	wg.Go(func() {
		for {
			select {
			case event, ok := <-subCh:
				if !ok {
					slog.Debug("Subscription channel closed", "name", name)
					return
				}
				broker.PublishMustDeliver(ctx, pubsub.UpdatedEvent, tea.Msg(event))
			case <-ctx.Done():
				slog.Debug("Subscription cancelled", "name", name)
				return
			}
		}
	})
}

func (app *App) InitSystemAgent(ctx context.Context) error {
	systemAgentCfg := app.config.Config().Agents[config.AgentSystem]
	if systemAgentCfg.ID == "" {
		return fmt.Errorf("system agent configuration is missing")
	}
	var err error
	app.AgentCoordinator, err = agent.NewCoordinator(
		ctx,
		app.config,
		app.Sessions,
		app.Messages,
		app.Permissions,
		app.History,
		app.FileTracker,
		app.GoalService,
		app.LSPManager,
		app.agentNotifications,
		app.runCompletions,
		app.Skills,
	)
	if err != nil {
		slog.Error("Failed to create system agent", "err", err)
		return err
	}
	app.GoalRuntime = app.AgentCoordinator.GoalRuntime()
	// Start the goal watchdog: a level-triggered sweep that revives
	// sessions holding an active goal but running nothing (process
	// restarted, continuation goroutine died, error left the session
	// idle). Opt out with options.agent.disable_goal_watchdog.
	if app.GoalRuntime != nil {
		var agentCfg config.AgentConfig
		if a := app.config.Config().Options.Agent; a != nil {
			agentCfg = *a
		}
		if !agentCfg.DisableGoalWatchdog {
			interval := time.Duration(agentCfg.GoalWatchdogIntervalSeconds) * time.Second
			app.GoalRuntime.StartWatchdog(interval)
			app.cleanupFuncs = append(app.cleanupFuncs, func(context.Context) error {
				app.GoalRuntime.StopWatchdog()
				return nil
			})
		}
	}
	return nil
}

// Subscribe sends events to the TUI as tea.Msgs.
func (app *App) Subscribe(program *tea.Program) {
	defer log.RecoverPanic("app.Subscribe", func() {
		slog.Info("TUI subscription panic: attempting graceful shutdown")
		program.Quit()
	})

	app.tuiWG.Add(1)
	tuiCtx, tuiCancel := context.WithCancel(app.globalCtx)
	app.cleanupFuncs = append(app.cleanupFuncs, func(context.Context) error {
		slog.Debug("Cancelling TUI message handler")
		tuiCancel()
		app.tuiWG.Wait()
		return nil
	})
	defer app.tuiWG.Done()

	events := app.events.Subscribe(tuiCtx)
	for {
		select {
		case <-tuiCtx.Done():
			slog.Debug("TUI message handler shutting down")
			return
		case ev, ok := <-events:
			if !ok {
				slog.Debug("TUI message channel closed")
				return
			}
			program.Send(ev.Payload)
		}
	}
}

// Shutdown performs a graceful shutdown of the application.
// CloseMemory releases the derived memory index and its vault watcher. It is
// idempotent so both the shutdown path and tests that replace the full
// shutdown callback can drop the same handles without leaking the SQLite
// file, which Windows refuses to delete while a handle stays open.
func (app *App) CloseMemory() error {
	var err error
	app.memoryOnce.Do(func() {
		if app.MemoryWatcher != nil {
			if werr := app.MemoryWatcher.Stop(); werr != nil {
				err = werr
			}
			app.MemoryWatcher = nil
		}
		if app.MemoryIndex != nil {
			if cerr := app.MemoryIndex.Close(); cerr != nil && err == nil {
				err = cerr
			}
			app.MemoryIndex = nil
		}
	})
	return err
}

func (app *App) Shutdown() {
	start := time.Now()
	defer func() { slog.Debug("Shutdown took " + time.Since(start).String()) }()

	// First, cancel all agents and wait for them to finish. This must complete
	// before closing the DB so agents can finish writing their state.
	// Quiesce the goal runtime before cancelling anything: the shutdown
	// cancellations must not be classified as user cancels, or every
	// in-flight goal gets paused on the way out and the watchdog could not
	// revive it after a restart.
	if app.GoalRuntime != nil {
		app.GoalRuntime.Quiesce()
	}
	if app.AgentCoordinator != nil {
		app.AgentCoordinator.CancelAll()
	}

	// Shared shutdown context for all timeout-bounded cleanup.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Drain any debounced message updates before the DB-close cleanup
	// runs in the parallel block below. message.Service buffers
	// streaming deltas (see internal/message/message.go) and we must
	// land them while the connection is still open.
	if app.Messages != nil {
		if err := app.Messages.FlushAll(shutdownCtx); err != nil {
			slog.Error("Failed to flush pending message updates on shutdown", "error", err)
		}
	}

	// Now run remaining cleanup tasks in parallel.
	var wg sync.WaitGroup

	// Kill all background shells.
	wg.Go(func() {
		shell.GetBackgroundShellManager().KillAll(shutdownCtx)
	})

	// Shutdown all LSP clients.
	wg.Go(func() {
		app.LSPManager.KillAll(shutdownCtx)
	})

	// Call all cleanup functions.
	for _, cleanup := range app.cleanupFuncs {
		if cleanup != nil {
			wg.Go(func() {
				if err := cleanup(shutdownCtx); err != nil {
					slog.Error("Failed to cleanup app properly on shutdown", "error", err)
				}
			})
		}
	}
	// Bound the cleanup wait: a cleanup function that hangs (or ignores
	// its context) must not hold the terminal hostage for minutes.
	// Anything still running when the deadline passes is abandoned;
	// process exit reclaims it.
	waitDone := make(chan struct{})
	go func() {
		wg.Wait()
		close(waitDone)
	}()
	select {
	case <-waitDone:
	case <-shutdownCtx.Done():
		slog.Warn("Cleanup did not finish before the shutdown deadline; continuing shutdown", "error", shutdownCtx.Err())
	}

	// Revoke sandbox container ACEs last: confined children (killed by
	// KillAll above) must be gone before their host-directory grants
	// are withdrawn, and cleanupFuncs run in parallel.
	//
	// The revoke goes through SetNamedSecurityInfo, which propagates
	// the ACE change through the whole tree; on a large workspace
	// that crawl can run for minutes. CleanupContainerGrants bounds
	// each revoke internally and takes a deadline-aware context, so
	// shutdown is never parked on the ACL mutex: anything left undone
	// when the deadline passes keeps its memo entry, and the ACEs are
	// re-granted (and re-revoked) at the next launch.
	aclCtx, aclCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer aclCancel()
	// Release this instance's lease before deciding on ACE teardown:
	// CleanupContainerGrants defers revocation while any sibling
	// instance's lease is still live, and our own lease must not
	// count.
	if err := sandbox.ReleaseInstanceLease(); err != nil {
		slog.Warn("Failed to release sandbox instance lease", "error", err)
	}
	if err := sandbox.CleanupContainerGrants(aclCtx); err != nil {
		slog.Warn("Failed to revoke sandbox container ACEs on shutdown", "error", err)
	}
}

// checkForUpdates checks for available updates.
func (app *App) checkForUpdates(ctx context.Context) {
	checkCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	info, err := update.Check(checkCtx, version.Version, update.Default)
	if err != nil || !info.Available() {
		return
	}
	app.events.Publish(pubsub.UpdatedEvent, UpdateAvailableMsg{
		CurrentVersion: info.Current,
		LatestVersion:  info.Latest,
		IsDevelopment:  info.IsDevelopment(),
	})
}
