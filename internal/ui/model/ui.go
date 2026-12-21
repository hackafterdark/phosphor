package model

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/spinner"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/pkg/catwalk"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/layout"
	"github.com/charmbracelet/ultraviolet/screen"
	"github.com/charmbracelet/x/editor"
	xstrings "github.com/charmbracelet/x/exp/strings"
	"github.com/hackafterdark/phosphor/internal/app"
	"github.com/hackafterdark/phosphor/internal/clipboard"
	"github.com/hackafterdark/phosphor/internal/commands"
	"github.com/hackafterdark/phosphor/internal/fsext"
	"github.com/hackafterdark/phosphor/internal/home"
	"github.com/hackafterdark/phosphor/internal/lock"
	memoryui "github.com/hackafterdark/phosphor/internal/memory/ui"
	"github.com/hackafterdark/phosphor/internal/stringext"
	"github.com/hackafterdark/phosphor/internal/ui/anim"
	"github.com/hackafterdark/phosphor/internal/ui/attachments"
	"github.com/hackafterdark/phosphor/internal/ui/chat"
	"github.com/hackafterdark/phosphor/internal/ui/common"
	"github.com/hackafterdark/phosphor/internal/ui/completions"
	"github.com/hackafterdark/phosphor/internal/ui/dialog"
	fimage "github.com/hackafterdark/phosphor/internal/ui/image"
	"github.com/hackafterdark/phosphor/internal/ui/logo"
	"github.com/hackafterdark/phosphor/internal/ui/notification"
	"github.com/hackafterdark/phosphor/internal/ui/styles"
	"github.com/hackafterdark/phosphor/internal/ui/util"
	"github.com/hackafterdark/phosphor/internal/update"
	"github.com/hackafterdark/phosphor/internal/version"
	"github.com/hackafterdark/phosphor/internal/workspace"
	"github.com/hackafterdark/phosphor/internal/workspaceindex"
	"github.com/hackafterdark/phosphor/pkg/agent"
	"github.com/hackafterdark/phosphor/pkg/agent/notify"
	agenttools "github.com/hackafterdark/phosphor/pkg/agent/tools"
	"github.com/hackafterdark/phosphor/pkg/agent/tools/mcp"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/goal"
	"github.com/hackafterdark/phosphor/pkg/history"
	"github.com/hackafterdark/phosphor/pkg/message"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/pubsub"
	"github.com/hackafterdark/phosphor/pkg/session"
	"github.com/hackafterdark/phosphor/pkg/skills"
)

// Compact mode breakpoints.
const (
	compactModeWidthBreakpoint  = 120
	compactModeHeightBreakpoint = 30
)

// If pasted text has more than 10 newlines, treat it as a file attachment.
const pasteLinesThreshold = 10

// If pasted text has more than 1000 columns, treat it as a file attachment.
const pasteColsThreshold = 1000

// Session details panel max height.
const sessionDetailsMaxHeight = 20

// TextareaMaxHeight is the maximum height of the prompt textarea.
const TextareaMaxHeight = 15

// editorHeightMargin is the vertical margin added to the textarea height to
// account for the attachments row (top) and bottom margin.
const editorHeightMargin = 2

// TextareaMinHeight is the minimum height of the prompt textarea.
const TextareaMinHeight = 3

// uiFocusState represents the current focus state of the UI.
type uiFocusState uint8

// Possible uiFocusState values.
const (
	uiFocusNone uiFocusState = iota
	uiFocusEditor
	uiFocusMain
)

type uiState uint8

// Possible uiState values.
const (
	uiOnboarding uiState = iota
	uiInitialize
	uiLanding
	uiChat
)

type openEditorMsg struct {
	Text string
}

type (
	// cancelTimerExpiredMsg is sent when the cancel timer expires.
	cancelTimerExpiredMsg struct{}

	// goalTimerTickMsg is sent every second while a goal is active to keep
	// the elapsed time display live.
	goalTimerTickMsg struct{}

	// userCommandsLoadedMsg is sent when user commands are loaded.
	userCommandsLoadedMsg struct {
		Commands []commands.CustomCommand
	}
	// mcpPromptsLoadedMsg is sent when mcp prompts are loaded.
	mcpPromptsLoadedMsg struct {
		Prompts []commands.MCPPrompt
	}
	// mcpStateChangedMsg is sent when there is a change in MCP client states.
	mcpStateChangedMsg struct {
		states map[string]mcp.ClientInfo
	}
	// sendMessageMsg is sent to send a message.
	// currently only used for mcp prompts.
	sendMessageMsg struct {
		Content     string
		Attachments []message.Attachment
	}

	// closeDialogMsg is sent to close the current dialog.
	closeDialogMsg struct{}

	// copyChatHighlightMsg is sent to copy the current chat highlight to clipboard.
	copyChatHighlightMsg struct{}

	// sessionFilesUpdatesMsg is sent when the files for this session have been updated
	sessionFilesUpdatesMsg struct {
		sessionFiles []SessionFile
	}
	// creditsUpdatedMsg is sent when the remaining Hyper credits have been
	// fetched from the API.
	creditsUpdatedMsg struct {
		credits int
	}
)

type slashCommandHandler func(args []string) tea.Cmd

// UI represents the main user interface model.
type UI struct {
	com            *common.Common
	session        *session.Session
	sessionFiles   []SessionFile
	recentSessions []session.Session

	// keeps track of read files while we don't have a session id
	sessionFileReads []string

	// initialSessionID is set when loading a specific session on startup.
	initialSessionID string
	// continueLastSession is set to continue the most recent session on startup.
	continueLastSession bool

	lastUserMessageTime int64

	// processStartTime records when this UI process began, used to detect a
	// rebuilt-on-disk binary (restart-needed badge). See restart.go.
	processStartTime time.Time

	// Paginated message history tracking
	allSessionMessages  []message.Message
	loadedMessagesCount int

	// The width and height of the terminal in cells.
	width  int
	height int
	layout uiLayout

	isTransparent bool

	focus uiFocusState
	state uiState

	keyMap KeyMap
	keyenh tea.KeyboardEnhancementsMsg

	dialog *dialog.Overlay
	status *Status

	// isCanceling tracks whether the user has pressed escape once to cancel.
	isCanceling bool

	header *header

	symbolIndex *workspaceindex.Store

	// Cached workspace search progress. Refreshed off the render path by
	// indexProgressTickCmd/indexProgressFetchedMsg, a tea.Cmd/Msg pair, so a
	// slow index read delays the next refresh instead of blocking a
	// keystroke — see internal/ui/AGENTS.md's "never do expensive work in
	// Update" rule, which applies equally to Draw since both run on the
	// single UI goroutine.
	indexProgress *workspaceindex.IndexProgress

	// Cached memory sources for the sidebar panel and the store tallies the
	// Memory panel renders, both refreshed off the render path on the same
	// schedule by memoryPanelTickCmd/memoryPanelFetchedMsg.
	memorySidebar []memoryui.Source
	memoryPanel   memoryPanelSnapshot

	// Memoized on-demand shared store the TUI opens when the app's startup index is
	// absent, so a one-shot startup open failure does not leave every memory surface
	// reporting "off" for the whole session (see (*UI).memoryStore).
	memFallback memoryFallbackState

	// Cached layout inputs to skip layout recalculation.
	cachedWidth, cachedHeight int
	cachedTextareaHeight      int
	cachedState               uiState
	cachedPillsHeight         int
	cachedForceCompactMode    bool

	// sendProgressBar instructs the TUI to send progress bar updates to the
	// terminal.
	sendProgressBar    bool
	progressBarEnabled bool

	// caps hold different terminal capabilities that we query for.
	caps common.Capabilities

	// Editor components
	textarea textarea.Model

	// Attachment list
	attachments *attachments.Attachments

	readyPlaceholder   string
	workingPlaceholder string

	// Completions state
	completions              *completions.Completions
	completionsOpen          bool
	completionsStartIndex    int
	completionsQuery         string
	completionsPositionStart image.Point // x,y where user typed '@'

	// Chat components
	chat *Chat

	// onboarding state
	onboarding struct {
		yesInitializeSelected bool
	}

	// slashMode indicates the editor is in slash-command mode (input starts with "/").
	// In this mode, Enter executes slash commands instead of sending a message.
	// Exits on Escape, Ctrl+X (clear prompt), or when input no longer starts with "/".
	slashMode     bool
	slashHandlers map[string]slashCommandHandler

	// lsp
	lspStates map[string]workspace.LSPClientInfo

	// mcp
	mcpStates map[string]mcp.ClientInfo

	// skills
	skillStates []*skills.SkillState

	// sidebarLogo keeps a cached version of the sidebar sidebarLogo.
	sidebarLogo string

	// sidebarSmallLogo caches the sidebar's own logo block, keyed by the width
	// and logo config it was rendered for, so a steady frame reuses the string
	// instead of re-running the figlet render. A key mismatch (resize, theme
	// change, logo config change) re-renders it.
	sidebarSmallLogo    string
	sidebarSmallLogoKey string

	// sidebarSections caches each visible section's rendered string so
	// tick-only frames (anim steps, spinner) reuse it instead of rebuilding
	// every section. Any state-changing message marks the cache stale; the
	// next draw rebuilds the entries and clears the flag. See
	// [UI.renderSidebarComponent].
	sidebarSections map[string]string
	sidebarStale    bool

	// sidebarScrollOffset tracks the vertical scroll position of the sidebar.
	sidebarScrollOffset int

	// gitBranchName caches the workspace's current git branch for the
	// sidebar's working_dir section. The branch can change while the
	// program runs (the agent or another terminal may check out a
	// different branch), so gitBranchCheckedAt timestamps the read and
	// gitBranch marks it done so a non-repo workspace isn't probed twice
	// in a row. See [UI.gitBranch].
	gitBranchName      string
	gitBranchLoaded    bool
	gitBranchCheckedAt time.Time

	// Notification state
	notifyBackend       notification.Backend
	notifyWindowFocused bool
	// custom commands & mcp commands
	customCommands []commands.CustomCommand
	mcpPrompts     []commands.MCPPrompt

	// forceCompactMode tracks whether compact mode is forced by user toggle
	forceCompactMode bool

	// userMessageAwaited is true when sendMessage has been called but the
	// corresponding CreatedEvent for the user message has not yet been
	// processed by appendSessionMessage. Used to delay clearing the textarea
	// until the user message is confirmed displayed in the chat. The Enter
	// gate only honors it while the agent is busy, so a lost echo cannot
	// wedge the input once the agent is idle.
	userMessageAwaited bool

	// isCompact tracks whether we're currently in compact layout mode (either
	// by user toggle or auto-switch based on window size)
	isCompact bool

	// detailsOpen tracks whether the details panel is open (in compact mode)
	detailsOpen bool

	// pills state
	pillsExpanded      bool
	pillsAutoExpanded  bool
	focusedPillSection pillSection
	promptQueue        int
	pillsView          string

	// Todo spinner
	todoSpinner    spinner.Model
	todoIsSpinning bool

	// mouse highlighting related state
	lastClickTime time.Time

	// currentGoal is the active goal for the current session.
	currentGoal *goal.Goal

	// Prompt history for up/down navigation through previous messages.
	promptHistory struct {
		messages []string
		index    int
		draft    string
	}
}

// New creates a new instance of the [UI] model.
func New(com *common.Common, initialSessionID string, continueLast bool) *UI {
	// Editor components
	ta := textarea.New()
	ta.SetStyles(com.Styles.Editor.Textarea)
	ta.ShowLineNumbers = false
	ta.CharLimit = -1
	ta.SetVirtualCursor(false)
	ta.DynamicHeight = true
	ta.MinHeight = TextareaMinHeight
	ta.MaxHeight = TextareaMaxHeight
	ta.Focus()

	ch := NewChat(com)

	keyMap := DefaultKeyMap()
	if com.Config() != nil && com.Config().Options != nil && com.Config().Options.TUI != nil && com.Config().Options.TUI.KeyBindings != nil {
		keyMap = KeyMapFromConfig(com.Config().Options.TUI.KeyBindings)
	}

	// Completions component
	comp := completions.New(
		com.Styles.Completions.Normal,
		com.Styles.Completions.Focused,
		com.Styles.Completions.Match,
	)

	todoSpinner := spinner.New(
		spinner.WithSpinner(spinner.MiniDot),
		spinner.WithStyle(com.Styles.Pills.TodoSpinner),
	)

	// Attachments component
	attachments := attachments.New(
		attachments.NewRenderer(
			com.Styles.Attachments.Normal,
			com.Styles.Attachments.Deleting,
			com.Styles.Attachments.Image,
			com.Styles.Attachments.Text,
			com.Styles.Attachments.Skill,
		),
		attachments.Keymap{
			DeleteMode: keyMap.Editor.AttachmentDeleteMode,
			DeleteAll:  keyMap.Editor.DeleteAllAttachments,
			Escape:     keyMap.Editor.Escape,
		},
	)

	header := newHeader(com)

	ui := &UI{
		com:                 com,
		dialog:              dialog.NewOverlay(),
		keyMap:              keyMap,
		textarea:            ta,
		chat:                ch,
		header:              header,
		completions:         comp,
		attachments:         attachments,
		todoSpinner:         todoSpinner,
		lspStates:           make(map[string]workspace.LSPClientInfo),
		mcpStates:           make(map[string]mcp.ClientInfo),
		notifyBackend:       notification.NoopBackend{},
		notifyWindowFocused: true,
		initialSessionID:    initialSessionID,
		continueLastSession: continueLast,
		skillStates:         skills.GetLatestStates(),
	}

	status := NewStatus(com, ui)

	ui.setEditorPrompt()
	ui.randomizePlaceholders()
	ui.textarea.Placeholder = ui.readyPlaceholder
	ui.status = status

	// Wire the workspace symbol index store for sidebar display.
	if aw, ok := com.Workspace.(*workspace.AppWorkspace); ok {
		if app := aw.App(); app != nil && app.SymbolIndex != nil {
			ui.symbolIndex = app.SymbolIndex
		}
	}

	// Initialize compact mode from config
	ui.forceCompactMode = com.Config().Options.TUI.CompactMode

	// set onboarding state defaults
	ui.onboarding.yesInitializeSelected = true

	desiredState := uiLanding
	desiredFocus := uiFocusEditor
	if !com.Config().IsConfigured() {
		desiredState = uiOnboarding
	} else if n, _ := com.Workspace.ProjectNeedsInitialization(); n {
		desiredState = uiInitialize
	}

	// set initial state
	ui.setState(desiredState, desiredFocus)

	opts := com.Config().Options

	// disable indeterminate progress bar
	ui.progressBarEnabled = opts.Progress == nil || *opts.Progress
	// enable transparent mode
	ui.isTransparent = opts.TUI.Transparent != nil && *opts.TUI.Transparent

	ui.registerSlashCommands()

	return ui
}

// Init initializes the UI model.
func (m *UI) Init() tea.Cmd {
	var cmds []tea.Cmd
	if m.processStartTime.IsZero() {
		m.processStartTime = time.Now()
	}
	if m.state == uiOnboarding {
		if cmd := m.openModelsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	}
	// load the user commands async
	cmds = append(cmds, m.loadCustomCommands())
	// load prompt history async
	cmds = append(cmds, m.loadPromptHistory())
	// load initial session if specified
	if cmd := m.loadInitialSession(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	// load recent sessions for the landing page
	cmds = append(cmds, m.loadRecentSessions())
	// Start the background refreshes for the sidebar's workspace-search and
	// memory panels; both are no-ops per tick when their underlying store
	// isn't configured.
	cmds = append(cmds, indexProgressTickCmd(), m.memoryPanelTickCmd())
	// Kick off the rebuilt-binary watcher so a stale process can badge itself.
	cmds = append(cmds, m.restartTickCmd())
	// Run one probe immediately so a stale process is flagged right away
	// rather than waiting a full interval.
	if cmd := m.checkRestartStaleCmd(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	return tea.Batch(cmds...)
}

// loadInitialSession loads the initial session if one was specified on startup.
func (m *UI) loadInitialSession() tea.Cmd {
	switch {
	case m.state != uiLanding:
		// Only load if we're in landing state (i.e., fully configured)
		return nil
	case m.initialSessionID != "":
		return m.loadSession(m.initialSessionID)
	case m.continueLastSession:
		return func() tea.Msg {
			sessions, err := m.com.Workspace.ListSessionsFiltered(context.Background())
			if err != nil || len(sessions) == 0 {
				return nil
			}
			return m.loadSession(sessions[0].ID)()
		}
	default:
		return nil
	}
}

// sendNotification returns a command that sends a notification if allowed by policy.
func (m *UI) sendNotification(n notification.Notification) tea.Cmd {
	if !m.shouldSendNotification() {
		return nil
	}

	return m.notifyBackend.Send(n)
}

// selectNotificationBackend chooses the appropriate notification backend based
// on terminal capabilities, environment, and user configuration. This is a pure
// function that should be called once during initialization or when capabilities
// change.
func selectNotificationBackend(caps common.Capabilities, cfg *config.Config) notification.Backend {
	// Check for explicit user preference first.
	if cfg != nil && cfg.Options != nil && cfg.Options.NotificationStyle != "" {
		switch cfg.Options.NotificationStyle {
		case "native":
			slog.Debug("Using native backend (user preference)")
			return notification.NewNativeBackend(notification.Icon)
		case "osc":
			slog.Debug("Using OSC backend (user preference)", "osc99_supported", caps.OSC99Notifications)
			return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
		case "bell":
			slog.Debug("Using bell backend (user preference)")
			return notification.NewBellBackend()
		case "disabled":
			slog.Debug("Notifications disabled (user preference)")
			return notification.NoopBackend{}
		case "auto":
			// Fall through to auto-detection below.
		default:
			slog.Warn("Unknown notification style, using auto", "style", cfg.Options.NotificationStyle)
		}
	}

	// Auto-detect based on environment and capabilities.
	_, isSSH := caps.Env.LookupEnv("SSH_TTY")

	// SSH sessions use terminal-based notifications (OSC 99 or 777).
	if isSSH {
		slog.Debug("Selected OSCBackend for SSH session", "osc99_supported", caps.OSC99Notifications)
		return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
	}

	// Local sessions: prefer OSC on macOS because the native backend (beeep)
	// uses terminal-notifier or AppleScript, which is slow and doesn't display
	// icons properly. OSC 99 provides a more polished experience with icon support.
	if runtime.GOOS == "darwin" {
		slog.Debug("Selected OSCBackend for local macOS session", "osc99_supported", caps.OSC99Notifications)
		return notification.NewOSCBackend(notification.Icon, caps.OSC99Notifications)
	}

	// Non-macOS local sessions use native OS notifications if focus events are supported.
	// Without focus events, we can't suppress notifications when focused, so
	// we disable them entirely to avoid spamming the user.
	if caps.ReportFocusEvents {
		slog.Debug("Selected NativeBackend for local session")
		return notification.NewNativeBackend(notification.Icon)
	}

	slog.Debug("Selected NoopBackend (focus events not supported)")
	return notification.NoopBackend{}
}

func (m *UI) updateNotificationBackend() {
	cfg := m.com.Config()
	m.notifyBackend = selectNotificationBackend(m.caps, cfg)
}

// shouldSendNotification returns true if notifications should be sent based on
// current state. Focus reporting must be supported, window must not be
// focused, and notifications must not be disabled in config.
func (m *UI) shouldSendNotification() bool {
	cfg := m.com.Config()
	if cfg != nil && cfg.Options != nil && cfg.Options.NotificationStyle == "disabled" {
		return false
	}
	return m.caps.ReportFocusEvents && !m.notifyWindowFocused
}

// setState changes the UI state and focus.
func (m *UI) setState(state uiState, focus uiFocusState) {
	if state == uiLanding {
		// Always turn off compact mode when going to landing
		m.isCompact = false
	}
	m.state = state
	m.focus = focus
	// Changing the state may change layout, so update it.
	m.updateLayoutAndSize()
}

// loadCustomCommands loads the custom commands asynchronously.
func (m *UI) loadCustomCommands() tea.Cmd {
	return func() tea.Msg {
		customCommands, err := commands.LoadCustomCommands(m.com.Config())
		if err != nil {
			slog.Error("Failed to load custom commands", "error", err)
		}
		// Append user-invocable skills as commands.
		skillEntries, err := m.com.Workspace.ListSkills(context.Background())
		if err != nil {
			slog.Error("Failed to load skill commands", "error", err)
		}
		customCommands = append(customCommands, commands.FromSkillCatalog(skillEntries)...)
		return userCommandsLoadedMsg{Commands: customCommands}
	}
}

// loadMCPrompts loads the MCP prompts asynchronously.
func (m *UI) loadMCPrompts() tea.Msg {
	prompts, err := commands.LoadMCPPrompts()
	if err != nil {
		slog.Error("Failed to load MCP prompts", "error", err)
	}
	if prompts == nil {
		// flag them as loaded even if there is none or an error
		prompts = []commands.MCPPrompt{}
	}
	return mcpPromptsLoadedMsg{Prompts: prompts}
}

// Update handles updates to the UI model.
func (m *UI) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmds []tea.Cmd
	// Tick-only frames keep the cached sidebar sections; anything else can
	// have changed an input, so the next draw rebuilds them.
	switch msg.(type) {
	case anim.StepMsg, spinner.TickMsg:
	default:
		m.sidebarStale = true
	}
	if m.hasSession() && m.isAgentBusy() {
		queueSize := m.com.Workspace.AgentQueuedPrompts(m.session.ID)
		if queueSize != m.promptQueue {
			m.promptQueue = queueSize
			m.updateLayoutAndSize()
		}
	}
	// Update terminal capabilities
	m.caps.Update(msg)
	switch msg := msg.(type) {
	case tea.EnvMsg:
		// Is this Windows Terminal?
		if !m.sendProgressBar {
			m.sendProgressBar = slices.Contains(msg, "WT_SESSION")
		}
		cmds = append(cmds, common.QueryCmd(uv.Environ(msg)))
	case tea.ModeReportMsg:
		m.updateNotificationBackend()
	case uv.UnknownOscEvent:
		m.updateNotificationBackend()
	case tea.FocusMsg:
		m.notifyWindowFocused = true
	case tea.BlurMsg:
		m.notifyWindowFocused = false
	case pubsub.Event[notify.Notification]:
		if cmd := m.handleAgentNotification(msg.Payload); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case loadSessionMsg:
		if m.forceCompactMode {
			m.isCompact = true
		}
		m.setState(uiChat, m.focus)
		m.session = msg.session
		m.currentGoal = nil
		m.sessionFiles = msg.files
		// The cached sidebar sources belong to whichever session was loaded
		// when fetchMemoryPanelCmd last ran; clear them now and kick off an
		// immediate refresh rather than showing the old session's sources
		// until the next memoryPanelTickMsg fires.
		m.memorySidebar = nil
		if cmd := m.fetchMemoryPanelCmd(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		cmds = append(cmds, m.startLSPs(msg.lspFilePaths()))
		cmds = append(cmds, func() tea.Msg {
			g, err := m.com.Workspace.GoalGet(context.Background(), m.session.ID)
			if err != nil || g == nil {
				return nil
			}
			if g.Status == goal.GoalActive {
				_ = m.com.Workspace.GoalStart(context.Background(), m.session.ID)
			}
			return pubsub.Event[goal.Goal]{
				Type:    pubsub.UpdatedEvent,
				Payload: *g,
			}
		})
		msgs, err := m.com.Workspace.ListMessages(context.Background(), m.session.ID)
		if err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		m.allSessionMessages = msgs
		limit := 100
		if m.com.Config() != nil && m.com.Config().Options != nil && m.com.Config().Options.TUI != nil {
			limit, _ = m.com.Config().Options.TUI.HistoryLimits()
		}
		topLevelCount := 0
		for _, msg := range msgs {
			if msg.Role == message.User || msg.Role == message.Assistant {
				topLevelCount++
			}
		}
		if topLevelCount < limit {
			limit = topLevelCount
		}
		m.loadedMessagesCount = limit
		var msgsToLoad []message.Message
		if len(msgs) > 0 {
			seenTopLevel := 0
			startIndex := len(msgs)
			for i := len(msgs) - 1; i >= 0; i-- {
				if msgs[i].Role == message.User || msgs[i].Role == message.Assistant {
					seenTopLevel++
				}
				startIndex = i
				if seenTopLevel == limit {
					break
				}
			}
			msgsToLoad = msgs[startIndex:]
		}
		if cmd := m.setSessionMessages(msgsToLoad); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.autoExpandPillsIfReasonable(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if hasInProgressTodo(m.session.Todos) {
			// only start spinner if there is an in-progress todo
			if m.isAgentBusy() {
				m.todoIsSpinning = true
				cmds = append(cmds, m.todoSpinner.Tick)
			}
			if hasInProgressGoal(m.currentGoal) {
				cmds = append(cmds, goalTimerTickCmd())
			}
			m.updateLayoutAndSize()
		}
		// Reload prompt history for the new session.
		m.historyReset()
		cmds = append(cmds, m.loadPromptHistory())
		m.updateLayoutAndSize()

	case sessionFilesUpdatesMsg:
		m.sessionFiles = msg.sessionFiles
		var paths []string
		for _, f := range msg.sessionFiles {
			paths = append(paths, f.LatestVersion.Path)
		}
		cmds = append(cmds, m.startLSPs(paths))

	case sendMessageMsg:
		cmds = append(cmds, m.sendMessage(msg.Content, msg.Attachments...))

	case userCommandsLoadedMsg:
		m.customCommands = msg.Commands
		dia := m.dialog.Dialog(dialog.CommandsID)
		if dia == nil {
			break
		}

		commands, ok := dia.(*dialog.Commands)
		if ok {
			commands.SetCustomCommands(m.customCommands)
		}

	case mcpStateChangedMsg:
		m.mcpStates = msg.states
	case mcpPromptsLoadedMsg:
		m.mcpPrompts = msg.Prompts
		dia := m.dialog.Dialog(dialog.CommandsID)
		if dia == nil {
			break
		}

		commands, ok := dia.(*dialog.Commands)
		if ok {
			commands.SetMCPPrompts(m.mcpPrompts)
		}

	case promptHistoryLoadedMsg:
		m.promptHistory.messages = msg.messages
		m.promptHistory.index = -1
		m.promptHistory.draft = ""

	case loadRecentSessionsMsg:
		m.recentSessions = msg

	case closeDialogMsg:
		m.dialog.CloseFrontDialog()

	case pubsub.Event[goal.Goal]:
		if m.session != nil && msg.Payload.SessionID == m.session.ID {
			prevHasInProgress := hasInProgressGoal(m.currentGoal)
			if msg.Type == pubsub.DeletedEvent {
				m.currentGoal = nil
			} else {
				m.currentGoal = &msg.Payload
				if hasInProgressGoal(m.currentGoal) {
					cmds = append(cmds, goalTimerTickCmd())
				}
			}
			if !prevHasInProgress && hasInProgressGoal(m.currentGoal) {
				if m.isAgentBusy() {
					m.todoIsSpinning = true
					cmds = append(cmds, m.todoSpinner.Tick)
				}
			}
			m.updateLayoutAndSize()
		}
	case pubsub.Event[session.Session]:
		cmds = append(cmds, m.loadRecentSessions())
		if msg.Type == pubsub.DeletedEvent {
			if m.session != nil && m.session.ID == msg.Payload.ID {
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
			break
		}
		if m.session != nil && msg.Payload.ID == m.session.ID {
			prevHasInProgress := hasInProgressTodo(m.session.Todos) || hasInProgressGoal(m.currentGoal)
			m.session = &msg.Payload
			if !prevHasInProgress && (hasInProgressTodo(m.session.Todos) || hasInProgressGoal(m.currentGoal)) {
				m.todoIsSpinning = true
				cmds = append(cmds, m.todoSpinner.Tick)
				m.updateLayoutAndSize()
			}
			m.autoExpandPillsIfReasonable()
		}
	case pubsub.Event[message.Message]:
		// Check if this is a child session message for an agent tool.
		if m.session == nil {
			break
		}
		if msg.Payload.SessionID != m.session.ID {
			// This might be a child session message from an agent tool.
			if cmd := m.handleChildSessionMessage(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
			break
		}
		switch msg.Type {
		case pubsub.CreatedEvent:
			exists := false
			for _, mMsg := range m.allSessionMessages {
				if mMsg.ID == msg.Payload.ID {
					exists = true
					break
				}
			}
			if !exists {
				m.allSessionMessages = append(m.allSessionMessages, msg.Payload)
				m.loadedMessagesCount++
				slog.Debug("new session message", "id", msg.Payload.ID, "role", msg.Payload.Role)
			}
			cmds = append(cmds, m.appendSessionMessage(msg.Payload))
			m.pruneHistoryIfNeeded()
		case pubsub.UpdatedEvent:
			for i, mMsg := range m.allSessionMessages {
				if mMsg.ID == msg.Payload.ID {
					m.allSessionMessages[i] = msg.Payload
					break
				}
			}
			cmds = append(cmds, m.updateSessionMessage(msg.Payload))
		case pubsub.DeletedEvent:
			m.chat.RemoveMessage(msg.Payload.ID)
			for i, mMsg := range m.allSessionMessages {
				if mMsg.ID == msg.Payload.ID {
					wasLoaded := i >= len(m.allSessionMessages)-m.loadedMessagesCount
					m.allSessionMessages = append(m.allSessionMessages[:i], m.allSessionMessages[i+1:]...)
					if wasLoaded {
						m.loadedMessagesCount--
					}
					break
				}
			}
			m.updateLoadMoreRemaining()
		}
		// start the spinner if there is a new message
		if (hasInProgressTodo(m.session.Todos) || hasInProgressGoal(m.currentGoal)) && m.isAgentBusy() && !m.todoIsSpinning {
			m.todoIsSpinning = true
			cmds = append(cmds, m.todoSpinner.Tick)
		}
		// stop the spinner if the agent is not busy anymore
		if m.todoIsSpinning && !m.isAgentBusy() {
			m.todoIsSpinning = false
		}
		// there is a number of things that could change the pills here so we want to re-render
		m.renderPills()
	case pubsub.Event[history.File]:
		cmds = append(cmds, m.handleFileEvent(msg.Payload))
	case pubsub.Event[app.LSPEvent]:
		m.lspStates = m.com.Workspace.LSPGetStates()
	case pubsub.Event[workspace.LSPEvent]:
		m.lspStates = m.com.Workspace.LSPGetStates()
	case pubsub.Event[skills.Event]:
		m.skillStates = msg.Payload.States
	case pubsub.Event[mcp.Event]:
		switch msg.Payload.Type {
		case mcp.EventStateChanged:
			return m, tea.Batch(
				m.handleStateChanged(),
				m.loadMCPrompts,
			)
		case mcp.EventPromptsListChanged:
			return m, handleMCPPromptsEvent(m.com.Workspace, msg.Payload.Name)
		case mcp.EventToolsListChanged:
			return m, handleMCPToolsEvent(m.com.Workspace, msg.Payload.Name)
		case mcp.EventResourcesListChanged:
			return m, handleMCPResourcesEvent(m.com.Workspace, msg.Payload.Name)
		}
	case pubsub.Event[permission.PermissionRequest]:
		if cmd := m.openPermissionsDialog(msg.Payload); cmd != nil {
			cmds = append(cmds, cmd)
		}
		if cmd := m.sendNotification(notification.Notification{
			Title:   "Phosphor is waiting...",
			Message: fmt.Sprintf("Permission required to execute \"%s\"", msg.Payload.ToolName),
		}); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case pubsub.Event[permission.PermissionNotification]:
		m.handlePermissionNotification(msg.Payload)
	case cancelTimerExpiredMsg:
		m.isCanceling = false
	case goalTimerTickMsg:
		if m.currentGoal != nil && m.currentGoal.Status == goal.GoalActive {
			m.renderPills()
			cmds = append(cmds, goalTimerTickCmd())
		}
	case indexProgressTickMsg:
		if cmd := m.fetchIndexProgressCmd(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		cmds = append(cmds, indexProgressTickCmd())
	case indexProgressFetchedMsg:
		m.indexProgress = msg.progress
	case memoryPanelTickMsg:
		if cmd := m.fetchMemoryPanelCmd(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		cmds = append(cmds, m.memoryPanelTickCmd())
	case memoryPanelFetchedMsg:
		if msg.snap.statsOK || msg.snap.integOK {
			m.memoryPanel = msg.snap
		}
		sessionID := ""
		if m.hasSession() {
			sessionID = m.session.ID
		}
		if msg.session == sessionID {
			m.memorySidebar = msg.sources
		}
	case restartCheckTickMsg:
		if cmd := m.checkRestartStaleCmd(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		cmds = append(cmds, m.restartTickCmd())
	case restartStaleMsg:
		// The executable on disk was rebuilt after this process started;
		// nudge the user to relaunch so they pick up the new code.
		if msg.stale {
			m.status.SetBadge("↻ restart")
		}
	case tea.TerminalVersionMsg:
		termVersion := strings.ToLower(msg.Name)
		// Only enable progress bar for the following terminals.
		if !m.sendProgressBar {
			m.sendProgressBar = xstrings.ContainsAnyOf(termVersion, "ghostty", "iterm2", "rio")
		}
		return m, nil
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.updateLayoutAndSize()
		if m.state == uiChat && m.chat.Follow() {
			if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	case tea.KeyboardEnhancementsMsg:
		m.keyenh = msg
		if msg.SupportsKeyDisambiguation() {
			m.keyMap.Models.SetHelp("ctrl+m", "models")
			m.keyMap.Editor.Newline.SetHelp("shift+enter", "newline")
		}
	case copyChatHighlightMsg:
		cmds = append(cmds, m.copyChatHighlight())
	case DelayedClickMsg:
		// Handle delayed single-click action (e.g., expansion).
		if _, cmd := m.chat.HandleDelayedClick(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case chat.LoadMoreMessagesMsg:
		cmds = append(cmds, m.loadMoreMessages())
	case tea.MouseClickMsg:
		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			m.dialog.Update(msg)
			return m, tea.Batch(cmds...)
		}

		if cmd := m.handleClickFocus(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}

		switch m.state {
		case uiChat:
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= m.layout.main.Min.X
			y -= m.layout.main.Min.Y
			if !image.Pt(msg.X, msg.Y).In(m.layout.sidebar) {
				if handled, cmd := m.chat.HandleMouseDown(x, y); handled {
					m.lastClickTime = time.Now()
					if cmd != nil {
						cmds = append(cmds, cmd)
					}
				}
			}
		}

	case tea.MouseMotionMsg:
		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			m.dialog.Update(msg)
			return m, tea.Batch(cmds...)
		}

		switch m.state {
		case uiChat:
			if msg.Y <= 0 {
				if cmd := m.chat.ScrollByAndAnimate(-1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				if !m.chat.SelectedItemInView() {
					m.chat.SelectPrev()
					if cmd := m.chat.ScrollToSelectedAndAnimate(); cmd != nil {
						cmds = append(cmds, cmd)
					}
				}
			} else if msg.Y >= m.chat.Height()-1 {
				if cmd := m.chat.ScrollByAndAnimate(1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				if !m.chat.SelectedItemInView() {
					m.chat.SelectNext()
					if cmd := m.chat.ScrollToSelectedAndAnimate(); cmd != nil {
						cmds = append(cmds, cmd)
					}
				}
			}

			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= m.layout.main.Min.X
			y -= m.layout.main.Min.Y
			m.chat.HandleMouseDrag(x, y)
		}

	case tea.MouseReleaseMsg:
		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			m.dialog.Update(msg)
			return m, tea.Batch(cmds...)
		}

		switch m.state {
		case uiChat:
			x, y := msg.X, msg.Y
			// Adjust for chat area position
			x -= m.layout.main.Min.X
			y -= m.layout.main.Min.Y
			if m.chat.HandleMouseUp(x, y) && m.chat.HasHighlight() {
				cmds = append(cmds, tea.Tick(doubleClickThreshold, func(t time.Time) tea.Msg {
					if time.Since(m.lastClickTime) >= doubleClickThreshold {
						return copyChatHighlightMsg{}
					}
					return nil
				}))
			}
		}
	case common.CoalescedWheelMsg:
		// Pass mouse events to dialogs first if any are open.
		if m.dialog.HasDialogs() {
			m.dialog.Update(msg)
			return m, tea.Batch(cmds...)
		}

		// Check if mouse is over the sidebar for sidebar scrolling.
		if m.layout.sidebar.Dx() > 0 && image.Pt(msg.Mouse.X, msg.Mouse.Y).In(m.layout.sidebar) {
			m.sidebarScrollOffset += int(msg.DeltaY)
			return m, tea.Batch(cmds...)
		}

		// Otherwise handle mouse wheel for chat. Use the coalesced delta
		// directly as the line count. Terminals like Ghostty send DeltaY=3
		// per physical wheel tick (matching their native scrollback), while
		// others send DeltaY=1.
		switch m.state {
		case uiChat:
			lines := int(msg.DeltaY)
			if lines == 0 {
				break
			}
			if cmd := m.chat.ScrollByAndAnimate(lines); cmd != nil {
				cmds = append(cmds, cmd)
			}
			if !m.chat.SelectedItemInView() {
				if lines < 0 {
					m.chat.SelectPrev()
				} else if m.chat.AtBottom() {
					m.chat.SelectLast()
				} else {
					m.chat.SelectNext()
				}
				if cmd := m.chat.ScrollToSelectedAndAnimate(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
	case anim.StepMsg:
		if m.state == uiChat {
			if cmd := m.chat.Animate(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
			if m.chat.Follow() {
				if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
	case spinner.TickMsg:
		if m.dialog.HasDialogs() {
			// route to dialog
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if m.state == uiChat && m.hasSession() && (hasInProgressTodo(m.session.Todos) || hasInProgressGoal(m.currentGoal)) && m.todoIsSpinning {
			var cmd tea.Cmd
			m.todoSpinner, cmd = m.todoSpinner.Update(msg)
			if cmd != nil {
				m.renderPills()
				cmds = append(cmds, cmd)
			}
		}

	case tea.KeyPressMsg:
		if cmd := m.handleKeyPressMsg(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case tea.PasteMsg:
		if cmd := m.handlePasteMsg(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case openEditorMsg:
		prevHeight := m.textarea.Height()
		m.textarea.SetValue(msg.Text)
		m.textarea.MoveToEnd()
		cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
	case util.InfoMsg:
		if msg.Type == util.InfoTypeError {
			slog.Error("Error reported", "error", msg.Msg)
			m.userMessageAwaited = false
		}
		m.status.SetInfoMsg(msg)
		ttl := msg.TTL
		if ttl <= 0 {
			ttl = DefaultStatusTTL
		}
		cmds = append(cmds, clearInfoMsgCmd(ttl))
	case app.UpdateAvailableMsg:
		text := fmt.Sprintf("Phosphor update available: v%s → v%s.", msg.CurrentVersion, msg.LatestVersion)
		if msg.IsDevelopment {
			text = fmt.Sprintf("This is a development version of Phosphor. The latest version is v%s.", msg.LatestVersion)
		}
		ttl := 10 * time.Second
		m.status.SetInfoMsg(util.InfoMsg{
			Type: util.InfoTypeUpdate,
			Msg:  text,
			TTL:  ttl,
		})
		cmds = append(cmds, clearInfoMsgCmd(ttl))
		// Also set a persistent, glanceable badge so the user can see later
		// that a newer release exists, even after the toast fades.
		m.status.SetBadge(fmt.Sprintf("↑ v%s", msg.LatestVersion))
		// Surface the latest version on the welcome screen under the current
		// version so users can glance at both.
		if m.header != nil {
			m.header.latestVersion = msg.LatestVersion
		}
	case util.ClearStatusMsg:
		m.status.ClearInfoMsg()
	case completions.CompletionItemsLoadedMsg:
		if m.completionsOpen {
			m.completions.SetItems(msg.Files, msg.Resources)
			if m.completionsQuery != "" {
				m.completions.Filter(m.completionsQuery)
			}
		}
	case uv.KittyGraphicsEvent:
		if !bytes.HasPrefix(msg.Payload, []byte("OK")) {
			slog.Warn("Unexpected Kitty graphics response",
				"response", string(msg.Payload),
				"options", msg.Options)
		}
	case dialog.ActionUpdateAttachment:
		m.attachments.UpdateContent(msg.FilePath, msg.Content)
	default:
		if m.dialog.HasDialogs() {
			if cmd := m.handleDialogMsg(msg); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}

	// This logic gets triggered on any message type, but should it?
	switch m.focus {
	case uiFocusMain:
	case uiFocusEditor:
		if m.com.Workspace.PermissionSkipRequests() {
			m.textarea.Placeholder = "Yolo mode!"
		} else if m.isAgentBusy() {
			m.textarea.Placeholder = m.workingPlaceholder
		} else {
			m.textarea.Placeholder = m.readyPlaceholder
		}
	}

	// at this point this can only handle [message.Attachment] message, and we
	// should return all cmds anyway.
	_ = m.attachments.Update(msg)
	return m, tea.Batch(cmds...)
}

// setSessionMessages sets the messages for the current session in the chat
func (m *UI) setSessionMessages(msgs []message.Message) tea.Cmd {
	var cmds []tea.Cmd
	// Build tool result map to link tool calls with their results
	msgPtrs := make([]*message.Message, len(msgs))
	for i := range msgs {
		msgPtrs[i] = &msgs[i]
	}
	toolResultMap := chat.BuildToolResultMap(msgPtrs)
	if len(msgPtrs) > 0 {
		m.lastUserMessageTime = msgPtrs[0].CreatedAt
	}

	// Add messages to chat with linked tool results
	items := make([]chat.MessageItem, 0, len(msgs)*2+1)

	// Prepend LoadMoreItem if there are remaining messages in the session
	totalTopLevel := 0
	for _, mMsg := range m.allSessionMessages {
		if mMsg.Role == message.User || mMsg.Role == message.Assistant {
			totalTopLevel++
		}
	}
	remaining := totalTopLevel - m.loadedMessagesCount
	if remaining > 0 {
		loadMoreItem := chat.NewLoadMoreItem(m.com.Styles, remaining)
		items = append(items, loadMoreItem)
	}

	for _, msg := range msgPtrs {
		switch msg.Role {
		case message.User:
			m.lastUserMessageTime = msg.CreatedAt
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.thinkingVisible(), m.toolOutputModeFor)...)
		case message.Assistant:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.thinkingVisible(), m.toolOutputModeFor)...)
			if msg.FinishPart() != nil && msg.FinishPart().Reason == message.FinishReasonEndTurn {
				infoItem := chat.NewAssistantInfoItem(m.com.Styles, msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
				items = append(items, infoItem)
			}
		default:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.thinkingVisible(), m.toolOutputModeFor)...)
		}
	}

	// Load nested tool calls for agent/agentic_fetch tools.
	m.loadNestedToolCalls(items)

	// If the user switches between sessions while the agent is working we want
	// to make sure the animations are shown.
	for _, item := range items {
		if animatable, ok := item.(chat.Animatable); ok {
			if cmd := animatable.StartAnimation(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}

	m.chat.SetMessages(items...)
	if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	m.chat.SelectLast()
	return tea.Sequence(cmds...)
}

// loadMoreMessages loads the next batch of previous messages and prepends them.
func (m *UI) loadMoreMessages() tea.Cmd {
	totalTopLevel := 0
	for _, msg := range m.allSessionMessages {
		if msg.Role == message.User || msg.Role == message.Assistant {
			totalTopLevel++
		}
	}

	if m.loadedMessagesCount >= totalTopLevel {
		return nil
	}

	var cmds []tea.Cmd

	batchSize := 50
	if m.com.Config() != nil && m.com.Config().Options != nil && m.com.Config().Options.TUI != nil {
		_, batchSize = m.com.Config().Options.TUI.HistoryLimits()
	}
	remainingTopLevel := totalTopLevel - m.loadedMessagesCount
	if remainingTopLevel < batchSize {
		batchSize = remainingTopLevel
	}

	newLoadedCount := m.loadedMessagesCount + batchSize

	// Find the startIndex and endIndex in allSessionMessages corresponding to the top-level messages
	seenTopLevel := 0
	startIndex := len(m.allSessionMessages)
	endIndex := len(m.allSessionMessages)

	for i := len(m.allSessionMessages) - 1; i >= 0; i-- {
		if m.allSessionMessages[i].Role == message.User || m.allSessionMessages[i].Role == message.Assistant {
			seenTopLevel++
		}
		if seenTopLevel == m.loadedMessagesCount {
			endIndex = i
		}
		if seenTopLevel == newLoadedCount {
			startIndex = i
			break
		}
	}

	msgsToPrepend := m.allSessionMessages[startIndex:endIndex]
	m.loadedMessagesCount = newLoadedCount

	msgPtrs := make([]*message.Message, len(msgsToPrepend))
	for i := range msgsToPrepend {
		msgPtrs[i] = &msgsToPrepend[i]
	}
	toolResultMap := chat.BuildToolResultMap(msgPtrs)

	items := make([]chat.MessageItem, 0, len(msgsToPrepend)*2)
	lastUserTime := m.lastUserMessageTime
	if len(msgPtrs) > 0 {
		lastUserTime = msgPtrs[0].CreatedAt
	}
	for _, msg := range msgPtrs {
		switch msg.Role {
		case message.User:
			lastUserTime = msg.CreatedAt
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.thinkingVisible(), m.toolOutputModeFor)...)
		case message.Assistant:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.thinkingVisible(), m.toolOutputModeFor)...)
			if msg.FinishPart() != nil && msg.FinishPart().Reason == message.FinishReasonEndTurn {
				infoItem := chat.NewAssistantInfoItem(m.com.Styles, msg, m.com.Config(), time.Unix(lastUserTime, 0))
				items = append(items, infoItem)
			}
		default:
			items = append(items, chat.ExtractMessageItems(m.com.Styles, msg, toolResultMap, m.thinkingVisible(), m.toolOutputModeFor)...)
		}
	}

	m.loadNestedToolCalls(items)

	for _, item := range items {
		if animatable, ok := item.(chat.Animatable); ok {
			if cmd := animatable.StartAnimation(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}

	if m.chat.Len() > 0 {
		if _, ok := m.chat.ItemAt(0).(*chat.LoadMoreItem); ok {
			m.chat.RemoveMessage("load-more")
		}
	}

	m.chat.PrependMessages(items...)

	newRemaining := totalTopLevel - m.loadedMessagesCount
	if newRemaining > 0 {
		loadMoreItem := chat.NewLoadMoreItem(m.com.Styles, newRemaining)
		m.chat.PrependMessages(loadMoreItem)
	}

	targetSelectIdx := len(items)
	if newRemaining > 0 {
		targetSelectIdx = len(items) + 1
	}

	m.chat.SetSelected(targetSelectIdx)
	m.chat.ScrollToSelected()

	return tea.Batch(cmds...)
}

// updateLoadMoreRemaining updates or removes the load-more item.
func (m *UI) updateLoadMoreRemaining() {
	totalTopLevel := 0
	for _, mMsg := range m.allSessionMessages {
		if mMsg.Role == message.User || mMsg.Role == message.Assistant {
			totalTopLevel++
		}
	}
	remaining := totalTopLevel - m.loadedMessagesCount

	if m.chat.Len() > 0 {
		if lm, ok := m.chat.ItemAt(0).(*chat.LoadMoreItem); ok {
			if remaining <= 0 {
				m.chat.RemoveMessage("load-more")
			} else {
				lm.SetRemaining(remaining)
			}
			return
		}
	}
	if remaining > 0 {
		loadMoreItem := chat.NewLoadMoreItem(m.com.Styles, remaining)
		m.chat.PrependMessages(loadMoreItem)
	}
}

// pruneHistoryIfNeeded unloads older messages from the top of the chat view if the loaded count exceeds the limit.
func (m *UI) pruneHistoryIfNeeded() {
	limit := 100
	if m.com.Config() != nil && m.com.Config().Options != nil && m.com.Config().Options.TUI != nil {
		limit, _ = m.com.Config().Options.TUI.HistoryLimits()
	}

	// Trigger pruning when loadedMessagesCount is more than 2x the limit
	triggerThreshold := limit * 2
	// slog.Debug("pruneHistoryIfNeeded", "loadedMessagesCount", m.loadedMessagesCount, "limit", limit, "triggerThreshold", triggerThreshold)
	if m.loadedMessagesCount <= triggerThreshold {
		return
	}

	// slog.Info("pruning chat history", "loadedMessagesCount", m.loadedMessagesCount, "limit", limit)

	// Prune down to limit
	for m.loadedMessagesCount > limit {
		startIdx := 0
		if m.chat.Len() > 0 {
			if _, ok := m.chat.ItemAt(0).(*chat.LoadMoreItem); ok {
				startIdx = 1
			}
		}

		if m.chat.Len() <= startIdx {
			break
		}

		item := m.chat.ItemAt(startIdx)
		if item == nil {
			break
		}

		msgItem, ok := item.(chat.MessageItem)
		if !ok {
			break
		}

		id := msgItem.ID()
		// Remove all items belonging to this message ID from the TUI chat list
		for m.chat.MessageItem(id) != nil {
			m.chat.RemoveMessage(id)
		}

		m.loadedMessagesCount--
	}

	// slog.Info("chat history pruned", "remaining", m.loadedMessagesCount, "chatLen", m.chat.Len())
	// Update or insert the LoadMoreItem at the top of the chat
	m.updateLoadMoreRemaining()
}

// loadNestedToolCalls recursively loads nested tool calls for agent/agentic_fetch tools.
func (m *UI) loadNestedToolCalls(items []chat.MessageItem) {
	for _, item := range items {
		nestedContainer, ok := item.(chat.NestedToolContainer)
		if !ok {
			continue
		}
		toolItem, ok := item.(chat.ToolMessageItem)
		if !ok {
			continue
		}

		tc := toolItem.ToolCall()
		messageID := toolItem.MessageID()

		// Get the agent tool session ID.
		agentSessionID := m.com.Workspace.CreateAgentToolSessionID(messageID, tc.ID)

		// Fetch nested messages.
		nestedMsgs, err := m.com.Workspace.ListMessages(context.Background(), agentSessionID)
		if err != nil || len(nestedMsgs) == 0 {
			continue
		}

		// Build tool result map for nested messages.
		nestedMsgPtrs := make([]*message.Message, len(nestedMsgs))
		for i := range nestedMsgs {
			nestedMsgPtrs[i] = &nestedMsgs[i]
		}
		nestedToolResultMap := chat.BuildToolResultMap(nestedMsgPtrs)

		// Extract nested tool items.
		var nestedTools []chat.ToolMessageItem
		for _, nestedMsg := range nestedMsgPtrs {
			nestedItems := chat.ExtractMessageItems(m.com.Styles, nestedMsg, nestedToolResultMap, m.thinkingVisible(), m.toolOutputModeFor)
			for _, nestedItem := range nestedItems {
				if nestedToolItem, ok := nestedItem.(chat.ToolMessageItem); ok {
					// Mark nested tools as simple (compact) rendering.
					if simplifiable, ok := nestedToolItem.(chat.Compactable); ok {
						simplifiable.SetCompact(true)
					}
					nestedTools = append(nestedTools, nestedToolItem)
				}
			}
		}

		// Recursively load nested tool calls for any agent tools within.
		nestedMessageItems := make([]chat.MessageItem, len(nestedTools))
		for i, nt := range nestedTools {
			nestedMessageItems[i] = nt
		}
		m.loadNestedToolCalls(nestedMessageItems)

		// Set nested tools on the parent.
		nestedContainer.SetNestedTools(nestedTools)
	}
}

// appendSessionMessage appends a new message to the current session in the chat
// if the message is a tool result it will update the corresponding tool call message
func (m *UI) appendSessionMessage(msg message.Message) tea.Cmd {
	var cmds []tea.Cmd

	existing := m.chat.MessageItem(msg.ID)
	if existing != nil {
		// message already exists, skip
		return nil
	}

	switch msg.Role {
	case message.User:
		m.lastUserMessageTime = msg.CreatedAt
		items := chat.ExtractMessageItems(m.com.Styles, &msg, nil, m.thinkingVisible(), m.toolOutputModeFor)
		for _, item := range items {
			if animatable, ok := item.(chat.Animatable); ok {
				if cmd := animatable.StartAnimation(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
		m.chat.AppendMessages(items...)
		if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		// User message confirmed in chat; the submit path normally clears the
		// textarea eagerly. This is a safety net for the (rare) case where the
		// box was not cleared at submit time. Only clear it when it is still
		// empty of any fresh draft, so a queued message echoing back later does
		// not wipe text the user has meanwhile typed for the next prompt.
		if m.userMessageAwaited {
			m.userMessageAwaited = false
			if strings.TrimSpace(m.textarea.Value()) == "" {
				prevHeight := m.textarea.Height()
				m.textarea.Reset()
				if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
	case message.Assistant:
		items := chat.ExtractMessageItems(m.com.Styles, &msg, nil, m.thinkingVisible(), m.toolOutputModeFor)
		for _, item := range items {
			if animatable, ok := item.(chat.Animatable); ok {
				if cmd := animatable.StartAnimation(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
		m.chat.AppendMessages(items...)
		if m.chat.Follow() {
			if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		if msg.FinishPart() != nil && msg.FinishPart().Reason == message.FinishReasonEndTurn {
			infoItem := chat.NewAssistantInfoItem(m.com.Styles, &msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
			m.chat.AppendMessages(infoItem)
			if m.chat.Follow() {
				if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
		}
	case message.Tool:
		for _, tr := range msg.ToolResults() {
			toolItem := m.chat.MessageItem(tr.ToolCallID)
			if toolItem == nil {
				// we should have an item!
				continue
			}
			if toolMsgItem, ok := toolItem.(chat.ToolMessageItem); ok {
				toolMsgItem.SetResult(&tr)
				if m.chat.Follow() {
					if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
						cmds = append(cmds, cmd)
					}
				}
			}
		}
	}
	return tea.Sequence(cmds...)
}

func (m *UI) handleClickFocus(msg tea.MouseClickMsg) (cmd tea.Cmd) {
	switch {
	case m.state != uiChat:
		return nil
	case image.Pt(msg.X, msg.Y).In(m.layout.sidebar):
		return nil
	case m.focus != uiFocusEditor && image.Pt(msg.X, msg.Y).In(m.layout.editor):
		m.focus = uiFocusEditor
		cmd = m.textarea.Focus()
		m.chat.Blur()
	case m.focus != uiFocusMain && image.Pt(msg.X, msg.Y).In(m.layout.main):
		m.focus = uiFocusMain
		m.textarea.Blur()
		m.chat.Focus()
	}
	return cmd
}

// updateSessionMessage updates an existing message in the current session in
// the chat when an assistant message is updated it may include updated tool
// calls as well that is why we need to handle creating/updating each tool call
// message too.
func (m *UI) updateSessionMessage(msg message.Message) tea.Cmd {
	var cmds []tea.Cmd
	var assistantMsg *message.Message
	if msg.Role == message.Assistant {
		assistantMsg = &msg
	}
	existingItem := m.chat.MessageItem(msg.ID)

	if existingItem != nil {
		if assistantItem, ok := existingItem.(*chat.AssistantMessageItem); ok {
			assistantItem.SetMessage(&msg)
		}
	}

	shouldRenderAssistant := chat.ShouldRenderAssistantMessage(&msg, m.thinkingVisible())
	isEndTurn := msg.FinishPart() != nil && msg.FinishPart().Reason == message.FinishReasonEndTurn
	// When thinking is hidden, an assistant message that carried only tool
	// calls is never extracted; if a later update adds response text, create
	// the missing item now (before its tool items) so the text appears live
	// instead of only after a session reload.
	if assistantMsg != nil && existingItem == nil && shouldRenderAssistant {
		insertAt := m.chat.Len()
		for _, tc := range msg.ToolCalls() {
			if toolItem := m.chat.MessageItem(tc.ID); toolItem != nil {
				for i := range m.chat.Len() {
					if m.chat.ItemAt(i) == toolItem {
						insertAt = i
						break
					}
				}
				break
			}
		}
		assistantItem := chat.NewAssistantMessageItem(m.com.Styles, assistantMsg)
		if assistant, ok := assistantItem.(*chat.AssistantMessageItem); ok {
			assistant.SetThinkingVisible(m.thinkingVisible())
			if cmd := assistant.StartAnimation(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
		m.chat.InsertMessagesAt(insertAt, assistantItem)
		if m.chat.Follow() {
			if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}
	// If the message of the assistant does not have any response just tool
	// calls we need to remove it, but keep the info item for end-of-turn
	// renders so the footer (model/provider/duration) remains visible when,
	// for example, a hook halts the turn.
	if !shouldRenderAssistant && len(msg.ToolCalls()) > 0 && existingItem != nil {
		m.chat.RemoveMessage(msg.ID)
		if !isEndTurn {
			if infoItem := m.chat.MessageItem(chat.AssistantInfoID(msg.ID)); infoItem != nil {
				m.chat.RemoveMessage(chat.AssistantInfoID(msg.ID))
			}
		}
	}

	if isEndTurn {
		if infoItem := m.chat.MessageItem(chat.AssistantInfoID(msg.ID)); infoItem == nil {
			newInfoItem := chat.NewAssistantInfoItem(m.com.Styles, &msg, m.com.Config(), time.Unix(m.lastUserMessageTime, 0))
			m.chat.AppendMessages(newInfoItem)
		}
	}

	var items []chat.MessageItem
	for _, tc := range msg.ToolCalls() {
		existingToolItem := m.chat.MessageItem(tc.ID)
		if toolItem, ok := existingToolItem.(chat.ToolMessageItem); ok {
			existingToolCall := toolItem.ToolCall()
			// only update if finished state changed or input changed
			// to avoid clearing the cache
			if (tc.Finished && !existingToolCall.Finished) || tc.Input != existingToolCall.Input {
				toolItem.SetToolCall(tc)
			}
		}
		if existingToolItem == nil {
			toolItem := chat.NewToolMessageItem(m.com.Styles, msg.ID, tc, nil, false)
			mode, limit := m.toolOutputModeFor(tc.Name)
			toolItem.SetOutputMode(mode, limit)
			items = append(items, toolItem)
		}
	}

	for _, item := range items {
		if animatable, ok := item.(chat.Animatable); ok {
			if cmd := animatable.StartAnimation(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}
	}

	m.chat.AppendMessages(items...)
	if m.chat.Follow() {
		if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.chat.SelectLast()
	}

	return tea.Sequence(cmds...)
}

// handleChildSessionMessage handles messages from child sessions (agent tools).
func (m *UI) handleChildSessionMessage(event pubsub.Event[message.Message]) tea.Cmd {
	var cmds []tea.Cmd

	// Only process messages with tool calls or results.
	if len(event.Payload.ToolCalls()) == 0 && len(event.Payload.ToolResults()) == 0 {
		return nil
	}

	// Check if this is an agent tool session and parse it.
	childSessionID := event.Payload.SessionID
	_, toolCallID, ok := m.com.Workspace.ParseAgentToolSessionID(childSessionID)
	if !ok {
		return nil
	}

	// Find the parent agent tool item.
	var agentItem chat.NestedToolContainer
	for i := 0; i < m.chat.Len(); i++ {
		item := m.chat.MessageItem(toolCallID)
		if item == nil {
			continue
		}
		if agent, ok := item.(chat.NestedToolContainer); ok {
			if toolMessageItem, ok := item.(chat.ToolMessageItem); ok {
				if toolMessageItem.ToolCall().ID == toolCallID {
					// Verify this agent belongs to the correct parent message.
					// We can't directly check parentMessageID on the item, so we trust the session parsing.
					agentItem = agent
					break
				}
			}
		}
	}

	if agentItem == nil {
		return nil
	}

	// Get existing nested tools.
	nestedTools := agentItem.NestedTools()

	// Update or create nested tool calls.
	for _, tc := range event.Payload.ToolCalls() {
		found := false
		for _, existingTool := range nestedTools {
			if existingTool.ToolCall().ID == tc.ID {
				existingTool.SetToolCall(tc)
				found = true
				break
			}
		}
		if !found {
			// Create a new nested tool item.
			nestedItem := chat.NewToolMessageItem(m.com.Styles, event.Payload.ID, tc, nil, false)
			if simplifiable, ok := nestedItem.(chat.Compactable); ok {
				simplifiable.SetCompact(true)
			}
			if animatable, ok := nestedItem.(chat.Animatable); ok {
				if cmd := animatable.StartAnimation(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			}
			nestedTools = append(nestedTools, nestedItem)
		}
	}

	// Update nested tool results.
	for _, tr := range event.Payload.ToolResults() {
		for _, nestedTool := range nestedTools {
			if nestedTool.ToolCall().ID == tr.ToolCallID {
				nestedTool.SetResult(&tr)
				break
			}
		}
	}

	// Update the agent item with the new nested tools.
	agentItem.SetNestedTools(nestedTools)

	// Update the chat so it updates the index map for animations to work as expected
	m.chat.UpdateNestedToolIDs(toolCallID)

	if m.chat.Follow() {
		if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.chat.SelectLast()
	}

	return tea.Sequence(cmds...)
}

func (m *UI) handleDialogMsg(msg tea.Msg) tea.Cmd {
	var cmds []tea.Cmd
	action := m.dialog.Update(msg)
	if action == nil {
		return tea.Batch(cmds...)
	}

	isOnboarding := m.state == uiOnboarding

	switch msg := action.(type) {
	// Generic dialog messages
	case dialog.ActionClose:
		if isOnboarding && m.dialog.ContainsDialog(dialog.ModelsID) {
			// The provider picker itself is inescapable during
			// onboarding, but esc on any dialog opened on top of it
			// (e.g. the custom provider wizard) returns to the picker.
			if front := m.dialog.DialogLast(); front != nil && front.ID() == dialog.ModelsID {
				break
			}
		}

		if m.dialog.ContainsDialog(dialog.FilePickerID) {
			defer fimage.ResetCache()
		}

		m.dialog.CloseFrontDialog()

		if isOnboarding {
			if cmd := m.openModelsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
		}

		if m.focus == uiFocusEditor {
			cmds = append(cmds, m.textarea.Focus())
		}
	case dialog.ActionCmd:
		if msg.Cmd != nil {
			cmds = append(cmds, msg.Cmd)
		}

	case dialog.ActionOAuthAPIKeyFallback:
		// The device flow was dismissed for a provider that also supports
		// API-key auth; swap it for the API-key dialog so the user can
		// still authenticate.
		m.dialog.CloseFrontDialog()
		apiDlg, cmd := dialog.NewAPIKeyInput(
			m.com,
			m.state == uiOnboarding,
			msg.Provider,
			msg.Model,
			msg.ModelType,
		)
		if cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.dialog.OpenDialogWithGrace(apiDlg)

	// Session dialog messages.
	case dialog.ActionSelectSession:
		m.dialog.CloseDialog(dialog.SessionsID)
		m.dialog.CloseDialog(dialog.CronSessionsID)
		cmds = append(cmds, m.loadSession(msg.Session.ID))

	case dialog.ActionRunJob:
		m.dialog.CloseDialog(dialog.CronJobsID)
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait..."))
			break
		}
		sessionTitle := msg.JobName + " (manual)"
		newSession, err := m.com.Workspace.CreateSession(context.Background(), sessionTitle)
		if err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		if err := m.com.Workspace.UpdateStateless(context.Background(), newSession.ID, false, "cron"); err != nil {
			slog.Error("failed to mark session as cron", "error", err)
		}
		m.session = &newSession
		cmds = append(cmds, m.loadSession(newSession.ID))
		m.setState(uiChat, m.focus)
		prompt := msg.Prompt
		cmds = append(cmds, func() tea.Msg {
			err := m.com.Workspace.AgentRun(context.Background(), newSession.ID, prompt)
			if err != nil {
				return util.InfoMsg{
					Type: util.InfoTypeError,
					Msg:  fmt.Sprintf("%v", err),
				}
			}
			return nil
		})

	case dialog.ActionEditJob:
		m.dialog.CloseDialog(dialog.CronJobsID)
		cmd, err := editor.Command(
			"phosphor",
			msg.JobPath,
		)
		if err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		cmds = append(cmds, tea.ExecProcess(cmd, func(err error) tea.Msg {
			if err != nil {
				return util.ReportError(err)()
			}
			return nil
		}))

	// Open dialog message.
	case dialog.ActionOpenDialog:
		m.dialog.CloseDialog(dialog.CommandsID)
		if cmd := m.openDialog(msg.DialogID); cmd != nil {
			cmds = append(cmds, cmd)
		}

	// Skills dialog messages.
	case dialog.ActionToggleSkill:
		name, disable := msg.Name, msg.Disable
		cmds = append(cmds, func() tea.Msg {
			if err := dialog.ToggleSkill(m.com.Workspace, name, disable); err != nil {
				return util.NewErrorMsg(err)
			}
			if disable {
				return util.NewInfoMsg("Skill " + name + " disabled")
			}
			return util.NewInfoMsg("Skill " + name + " enabled")
		})
	case dialog.ActionShowSkillDetail:
		m.dialog.OpenDialog(dialog.NewSkillDetail(m.com, msg.Skill, msg.Source))
		skill := msg.Skill
		cmds = append(cmds, func() tea.Msg {
			content, err := dialog.SkillFileContent(skill)
			return dialog.SkillDetailLoadedMsg{Content: content, Err: err}
		})

	// Command dialog messages.
	case dialog.ActionToggleYoloMode:
		yolo := !m.com.Workspace.PermissionSkipRequests()
		m.com.Workspace.PermissionSetSkipRequests(yolo)
		m.setEditorPrompt()
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionSelectNotificationStyle:
		cfg := m.com.Config()
		if cfg != nil && cfg.Options != nil {
			cfg.Options.NotificationStyle = msg.Style
			if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.notification_style", msg.Style); err != nil {
				cmds = append(cmds, util.ReportError(err))
			} else {
				cmds = append(cmds, util.CmdHandler(util.NewInfoMsg("Notifications set to: "+msg.Style)))
			}
			// Reinitialize notification backend with new style.
			m.notifyBackend = selectNotificationBackend(m.caps, cfg)
		}
		m.dialog.CloseDialog(dialog.NotificationsID)
	case dialog.ActionSetStructuralSearchLanguages:
		languages := msg.Languages
		if languages == nil {
			// nil means "inherit from global" — delete the key from workspace.
			if err := m.com.Workspace.RemoveConfigField(config.ScopeWorkspace, "options.agent.structural_search_languages"); err != nil {
				cmds = append(cmds, util.ReportError(err))
			} else {
				cmds = append(cmds, util.CmdHandler(util.NewInfoMsg("Structural search: inheriting from global config")))
			}
		} else if len(languages) == 0 {
			if err := m.com.Workspace.SetConfigField(config.ScopeWorkspace, "options.agent.structural_search_languages", languages); err != nil {
				cmds = append(cmds, util.ReportError(err))
			} else {
				cmds = append(cmds, util.CmdHandler(util.NewInfoMsg("Structural search languages: all languages")))
			}
		} else {
			if err := m.com.Workspace.SetConfigField(config.ScopeWorkspace, "options.agent.structural_search_languages", languages); err != nil {
				cmds = append(cmds, util.ReportError(err))
			} else {
				cmds = append(cmds, util.CmdHandler(util.NewInfoMsg("Structural search languages: "+strings.Join(languages, ", "))))
			}
		}
		m.dialog.CloseDialog(dialog.LanguagesID)
	case dialog.ActionNewSession:
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before starting a new session..."))
			break
		}
		if cmd := m.newSession(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionSetupProvider:
		cmds = append(cmds, m.setupProvider(msg))
	case dialog.ActionDeleteProvider:
		cmds = append(cmds, m.deleteCustomProvider(msg))
	case dialog.ActionUpdateProviderField:
		cmds = append(cmds, m.updateProviderField(msg))
	case dialog.ActionUpdateProviderModels:
		cmds = append(cmds, m.updateProviderModels(msg))
	case dialog.ActionSummarize:
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before summarizing session..."))
			break
		}
		cmds = append(cmds, func() tea.Msg {
			err := m.com.Workspace.AgentSummarize(context.Background(), msg.SessionID)
			if err != nil {
				return util.ReportError(err)()
			}
			return nil
		})
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionClearPrompt:
		m.textarea.Reset()
		m.attachments.Reset()
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleWorkspaceFullTextEnabled:
		wi := workspaceFullText(m.com.Config())
		newVal := !(wi != nil && wi.Enabled)
		if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "workspace_search.fulltext.enabled", newVal); err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		if ws := m.com.Config().WorkspaceSearch; ws != nil && ws.FullText != nil {
			ws.FullText.Enabled = newVal
		}
		if newVal {
			cmds = append(cmds, util.ReportInfo("Workspace index enabled"))
			cmds = append(cmds, m.startWorkspaceIndexBuild())
		} else {
			cmds = append(cmds, util.ReportInfo("Workspace index disabled (restart to stop the live watcher)"))
		}
	case dialog.ActionToggleWorkspaceFullTextAutoIndex:
		wi := workspaceFullText(m.com.Config())
		if wi == nil || !wi.Enabled {
			cmds = append(cmds, util.ReportWarn("Enable the workspace index first to configure auto-update"))
			break
		}
		newVal := !wi.AutoIndexEnabled()
		if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "workspace_search.fulltext.auto_index", newVal); err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}
		if ws := m.com.Config().WorkspaceSearch; ws != nil && ws.FullText != nil {
			v := newVal
			ws.FullText.AutoIndex = &v
		}
		if newVal {
			cmds = append(cmds, util.ReportInfo("Auto-update enabled (restart to start the watcher)"))
		} else {
			cmds = append(cmds, util.ReportInfo("Auto-update disabled (restart to stop the watcher)"))
		}
	case dialog.ActionUpdateWorkspaceIndex:
		if m.symbolIndex == nil {
			cmds = append(cmds, util.ReportWarn("Workspace index is not available"))
			break
		}
		cmds = append(cmds, m.startWorkspaceIndexBuild())
	case dialog.ActionRebuildWorkspaceIndex:
		if m.symbolIndex == nil {
			cmds = append(cmds, util.ReportWarn("Workspace index is not available"))
			break
		}
		cmds = append(cmds, m.startWorkspaceIndexRebuild())
	case dialog.ActionClearWorkspaceIndex:
		if m.symbolIndex == nil {
			cmds = append(cmds, util.ReportWarn("Workspace index is not available"))
			break
		}
		store := m.symbolIndex
		cmds = append(cmds, func() tea.Msg {
			if err := store.Clear(context.Background()); err != nil {
				return util.NewErrorMsg(err)
			}
			return util.NewInfoMsg("Workspace index cleared")
		})
	case dialog.ActionPruneSessions:
		// Deprecated: prune now goes through the PruneDays dialog.
		// Kept for backwards compatibility.
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait..."))
			break
		}
		cmds = append(cmds, func() tea.Msg {
			cutoff := time.Now().AddDate(0, 0, -30)
			count, err := m.com.Workspace.BulkDeleteSessions(context.Background(), cutoff)
			if err != nil {
				return util.ReportError(err)
			}
			return util.ReportInfo(fmt.Sprintf("Pruned %d sessions older than 30 days", count))
		})
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionPruneDays:
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait..."))
			break
		}
		cmds = append(cmds, func() tea.Msg {
			cutoff := time.Now().AddDate(0, 0, -msg.Days)
			count, err := m.com.Workspace.BulkDeleteSessions(context.Background(), cutoff)
			if err != nil {
				return util.ReportError(err)
			}
			return util.ReportInfo(fmt.Sprintf("Pruned %d sessions older than %d days", count, msg.Days))
		})
		m.dialog.CloseDialog(dialog.PruneDaysID)
	case dialog.ActionToggleHelp:
		m.status.ToggleHelp()
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionExternalEditor:
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is working, please wait..."))
			break
		}
		cmds = append(cmds, m.openEditor(m.textarea.Value()))
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleCompactMode:
		cmds = append(cmds, m.toggleCompactMode())
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionTogglePills:
		if cmd := m.togglePillsExpanded(); cmd != nil {
			cmds = append(cmds, cmd)
		}
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionToggleTransparentBackground:
		cmds = append(cmds, func() tea.Msg {
			cfg := m.com.Config()
			if cfg == nil {
				return util.ReportError(errors.New("configuration not found"))()
			}

			isTransparent := cfg.Options != nil && cfg.Options.TUI.Transparent != nil && *cfg.Options.TUI.Transparent
			newValue := !isTransparent
			if err := m.com.Workspace.SetConfigField(config.ScopeGlobal, "options.tui.transparent", newValue); err != nil {
				return util.ReportError(err)()
			}
			m.isTransparent = newValue

			status := "disabled"
			if newValue {
				status = "enabled"
			}
			return util.NewInfoMsg("Transparent background " + status)
		})
		m.dialog.CloseDialog(dialog.CommandsID)
	case dialog.ActionSetThinkingVisible:
		cfg := m.com.Config()
		if cfg != nil && cfg.Options != nil && cfg.Options.TUI != nil {
			cfg.Options.TUI.ShowThinking = &msg.Visible
			cmds = append(cmds, m.persistConfigField(config.ScopeGlobal, "options.tui.show_thinking", msg.Visible))
		}
		for i := range m.chat.Len() {
			if item, ok := m.chat.ItemAt(i).(*chat.AssistantMessageItem); ok {
				item.SetThinkingVisible(msg.Visible)
			}
		}
		// Messages whose only visible content was reasoning are omitted while
		// thinking is hidden; when thinking is turned back on, restore them so
		// the transcript matches the setting instead of staying silently
		// incomplete until the session is reloaded.
		if msg.Visible {
			m.restoreOmittedAssistantItems()
		}
	case dialog.ActionSetCompactMode:
		// Apply the layout live, then persist; the workspace write is I/O
		// and belongs in a tea.Cmd.
		m.forceCompactMode = msg.Enabled
		m.updateLayoutAndSize()
		cmds = append(cmds, func() tea.Msg {
			if err := m.com.Workspace.SetCompactMode(config.ScopeGlobal, msg.Enabled); err != nil {
				return util.NewErrorMsg(err)
			}
			return nil
		})
	case dialog.ActionSetToolOutputMode:
		cmds = append(cmds, m.applyToolOutputMode(msg.Tool, msg.Mode))
		// The override can add a new per-tool row; rebuild the open dialog
		// so it appears without reopening.
		if dia := m.dialog.Dialog(dialog.PreferencesID); dia != nil {
			if prefs, ok := dia.(*dialog.Preferences); ok {
				prefs.Refresh()
			}
		}
	case dialog.ActionSetToolOutputLimit:
		cmds = append(cmds, m.applyToolOutputLimit(msg.Limit))
	case dialog.ActionSetTheme:
		m.dialog.CloseDialog(dialog.ThemesID)
		// The live swap happens immediately; persistence runs in a
		// tea.Cmd so no I/O blocks the update loop.
		cfg := m.com.Config()
		if cfg == nil || cfg.Options == nil {
			cmds = append(cmds, util.ReportWarn("Config not loaded"))
			break
		}
		if cfg.Options.TUI == nil {
			cfg.Options.TUI = &config.TUIOptions{}
		}
		cfg.Options.TUI.Theme = msg.Name
		// The provider ID is not consulted for the default (empty) theme,
		// and file themes fall back to the default provider base anyway.
		m.applyTheme(styles.Theme(msg.Name, "", m.com.Workspace.WorkingDir()))
		// The theme row in the preferences dialog (if open) should reflect
		// the new value.
		if pref, ok := m.dialog.Dialog(dialog.PreferencesID).(*dialog.Preferences); ok {
			pref.Refresh()
		}
		label := msg.Name
		if label == "" {
			label = "default"
		}
		cmds = append(cmds, util.ReportInfo("Theme set to "+label))
		cmds = append(cmds, m.persistConfigField(config.ScopeGlobal, "options.tui.theme", msg.Name))
	case dialog.ActionQuit:
		cmds = append(cmds, tea.Quit)
	case dialog.ActionEnableDockerMCP:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.enableDockerMCP)
	case dialog.ActionDisableDockerMCP:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, m.disableDockerMCP)
	case dialog.ActionToggleMCPServer:
		m.dialog.CloseDialog(dialog.MCPManagementID)
		cmds = append(cmds, m.toggleMCPServer(msg))
	case dialog.ActionRestartMCPServer:
		m.dialog.CloseDialog(dialog.MCPManagementID)
		cmds = append(cmds, m.restartMCPServer(msg))
	case dialog.ActionInitializeProject:
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before summarizing session..."))
			break
		}
		cmds = append(cmds, m.initializeProject())
		m.dialog.CloseDialog(dialog.CommandsID)

	case dialog.ActionCheckUpdates:
		m.dialog.CloseDialog(dialog.CommandsID)
		cmds = append(cmds, func() tea.Msg {
			result, err := update.Run(context.Background(), version.Version, update.RunOptions{
				Mode: update.ModeAuto,
			})
			if err != nil {
				return util.NewErrorMsg(err)
			}
			return util.NewInfoMsg(result.Detail)
		})

	case dialog.ActionSelectModel:
		if cmd := m.handleSelectModel(msg); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ActionModelSettings:
		if m.isAgentBusy() {
			cmds = append(cmds, util.ReportWarn("Agent is busy, please wait..."))
			break
		}

		cfg := m.com.Config()
		if cfg == nil {
			cmds = append(cmds, util.ReportError(errors.New("configuration not found")))
			break
		}

		agentCfg, ok := cfg.Agents[config.AgentSystem]
		if !ok {
			cmds = append(cmds, util.ReportError(errors.New("agent configuration not found")))
			break
		}

		currentModel := cfg.Models[agentCfg.Model]
		if msg.Thinking != nil {
			currentModel.Think = *msg.Thinking
		}
		if msg.EnableThinking != nil {
			currentModel.EnableThinking = *msg.EnableThinking
		}
		if msg.ReasoningEffort != nil {
			currentModel.ReasoningEffort = *msg.ReasoningEffort
		}
		// The text rows are always present in the dialog, so a nil value
		// means the user cleared the override.
		currentModel.Temperature = msg.Temperature
		currentModel.TopP = msg.TopP
		currentModel.TopK = msg.TopK
		currentModel.MinP = msg.MinP
		currentModel.PresencePenalty = msg.PresencePenalty
		currentModel.RepetitionPenalty = msg.RepetitionPenalty
		if msg.MaxTokens != nil {
			currentModel.MaxTokens = *msg.MaxTokens
		} else {
			currentModel.MaxTokens = 0
		}
		currentModel.MaxThinkingTokens = msg.MaxThinkingTokens
		if err := m.com.Workspace.UpdatePreferredModel(config.ScopeGlobal, agentCfg.Model, currentModel); err != nil {
			cmds = append(cmds, util.ReportError(err))
			break
		}

		cmds = append(cmds, func() tea.Msg {
			if err := m.com.Workspace.UpdateAgentModel(context.TODO()); err != nil {
				return util.ReportError(err)()
			}
			return util.NewInfoMsg("Model settings updated")
		})
		m.dialog.CloseDialog(dialog.ModelSettingsID)
	case dialog.ActionPermissionResponse:
		m.dialog.CloseDialog(dialog.PermissionsID)
		switch msg.Action {
		case dialog.PermissionAllow:
			m.com.Workspace.PermissionGrant(msg.Permission)
		case dialog.PermissionAllowForSession:
			m.com.Workspace.PermissionGrantPersistent(msg.Permission)
		case dialog.PermissionDeny:
			m.com.Workspace.PermissionDeny(msg.Permission)
		}

	case dialog.ActionFilePickerSelected:
		cmds = append(cmds, tea.Sequence(
			msg.Cmd(),
			func() tea.Msg {
				m.dialog.CloseDialog(dialog.FilePickerID)
				return nil
			},
			func() tea.Msg {
				fimage.ResetCache()
				return nil
			},
		))

	case dialog.ActionRunCustomCommand:
		if len(msg.Arguments) > 0 && msg.Args == nil {
			m.dialog.CloseFrontDialog()
			argsDialog := dialog.NewArguments(
				m.com,
				"Custom Command Arguments",
				"",
				msg.Arguments,
				msg, // Pass the action as the result
			)
			m.dialog.OpenDialog(argsDialog)
			break
		}
		content := msg.Content
		if msg.Args != nil {
			content = substituteArgs(content, msg.Args)
		}
		// If this is a skill command, format it using the skill's FormatInvocation method
		if msg.Skill != nil {
			content = msg.Skill.FormatInvocation()
		}
		cmds = append(cmds, m.sendMessage(content))
		m.dialog.CloseFrontDialog()
	case dialog.ActionAttachSkill:
		m.dialog.CloseFrontDialog()
		cmds = append(cmds, m.attachSkill(msg.ID, msg.Name))
	case dialog.ActionRunMCPPrompt:
		if len(msg.Arguments) > 0 && msg.Args == nil {
			m.dialog.CloseFrontDialog()
			title := cmp.Or(msg.Title, "MCP Prompt Arguments")
			argsDialog := dialog.NewArguments(
				m.com,
				title,
				msg.Description,
				msg.Arguments,
				msg, // Pass the action as the result
			)
			m.dialog.OpenDialog(argsDialog)
			break
		}
		cmds = append(cmds, m.runMCPPrompt(msg.ClientID, msg.PromptID, msg.Args))
	case dialog.ActionSetGoal:
		if msg.Args == nil {
			m.dialog.CloseFrontDialog()
			m.dialog.OpenDialog(dialog.NewGoalInput(m.com, msg))
			break
		}
		objective := strings.TrimSpace(msg.Args["objective"])
		if objective == "" {
			cmds = append(cmds, util.ReportWarn("Please provide an objective for the goal."))
			break
		}
		if !m.com.Workspace.AgentIsReady() {
			cmds = append(cmds, util.ReportError(fmt.Errorf("coder agent is not initialized")))
			break
		}
		// Mirror sendMessage: create session synchronously so UI can subscribe
		// to its events before the goal runtime starts publishing messages.
		if !m.hasSession() {
			newSession, err := m.com.Workspace.CreateSession(context.Background(), "New Session")
			if err != nil {
				cmds = append(cmds, util.ReportError(err))
				break
			}
			if m.forceCompactMode {
				m.isCompact = true
			}
			m.session = &newSession
			cmds = append(cmds, m.loadSession(newSession.ID))
			m.setState(uiChat, m.focus)
		}
		sessionID := m.session.ID
		cmds = append(cmds, func() tea.Msg {
			g, err := m.com.Workspace.GoalSet(context.Background(), sessionID, objective)
			if err != nil {
				return util.ReportError(err)()
			}
			return pubsub.Event[goal.Goal]{
				Type:    pubsub.UpdatedEvent,
				Payload: *g,
			}
		})
		m.dialog.CloseFrontDialog()
	case dialog.ActionGoalClear:
		cmds = append(cmds, func() tea.Msg {
			if !m.hasSession() {
				return nil
			}
			g, err := m.com.Workspace.GoalClear(context.Background(), m.session.ID)
			if err != nil {
				return util.ReportError(err)()
			}
			if g == nil {
				return util.NewInfoMsg("No active goal to clear.")
			}
			return pubsub.Event[goal.Goal]{
				Type:    pubsub.DeletedEvent,
				Payload: *g,
			}
		})
		m.dialog.CloseFrontDialog()
	case dialog.ActionGoalPause:
		cmds = append(cmds, func() tea.Msg {
			if !m.hasSession() {
				return util.NewInfoMsg("No active session.")
			}
			g, err := m.com.Workspace.GoalPause(context.Background(), m.session.ID)
			if err != nil {
				return util.ReportError(err)()
			}
			if g == nil {
				return util.NewInfoMsg("No active goal to pause.")
			}
			return pubsub.Event[goal.Goal]{
				Type:    pubsub.UpdatedEvent,
				Payload: *g,
			}
		})
		m.dialog.CloseFrontDialog()
	case dialog.ActionGoalResume:
		cmds = append(cmds, func() tea.Msg {
			if !m.hasSession() {
				return util.NewInfoMsg("No active session.")
			}
			g, err := m.com.Workspace.GoalResume(context.Background(), m.session.ID)
			if err != nil {
				return util.ReportError(err)()
			}
			if g == nil {
				return util.NewInfoMsg("No active goal to resume.")
			}
			return pubsub.Event[goal.Goal]{
				Type:    pubsub.UpdatedEvent,
				Payload: *g,
			}
		})
		m.dialog.CloseFrontDialog()
	case dialog.ActionRunSlashCommand:
		m.dialog.CloseFrontDialog()
		line := strings.TrimSpace(msg.Line)
		if line == "" {
			break
		}
		if !strings.HasPrefix(line, "/") {
			line = "/" + line
		}
		if cmd := m.handleSlashCommand(line); cmd != nil {
			cmds = append(cmds, cmd)
		}

	// Memory review dialog messages. The dialog stays presentational: it
	// names what the reviewer decided, and the vault work rides a command
	// that re-sends the queue once the store has moved.
	case dialog.ActionReviewMemory:
		cmds = append(cmds, m.decideMemoryReview(msg.Item, msg.Decision))
	case dialog.ActionRefreshMemoryReview:
		cmds = append(cmds, m.loadMemoryReviewData())
	default:
		cmds = append(cmds, util.CmdHandler(msg))
	}

	return tea.Batch(cmds...)
}

// substituteArgs replaces $ARG_NAME placeholders in content with actual values.
func substituteArgs(content string, args map[string]string) string {
	for name, value := range args {
		placeholder := "$" + name
		content = strings.ReplaceAll(content, placeholder, value)
	}
	return content
}

// handleSelectModel performs the model selection after any provider
// pre-checks have completed.
func (m *UI) handleSelectModel(msg dialog.ActionSelectModel) tea.Cmd {
	var cmds []tea.Cmd

	// we ignore dialogs with the oauth id as they need to be able to be dismissed
	if m.isAgentBusy() && !m.dialog.ContainsDialog(dialog.OAuthID) {
		return util.ReportWarn("Agent is busy, please wait...")
	}

	cfg := m.com.Config()
	if cfg == nil {
		return util.ReportError(errors.New("configuration not found"))
	}

	var (
		providerID   = msg.Model.Provider
		isCopilot    = providerID == string(catwalk.InferenceProviderCopilot)
		isConfigured = func() bool { _, ok := cfg.Providers.Get(providerID); return ok }
		isOnboarding = m.state == uiOnboarding
	)

	// Attempt to import GitHub Copilot tokens from VSCode if available.
	if isCopilot && !isConfigured() && !msg.ReAuthenticate {
		m.com.Workspace.ImportCopilot()
	}

	if !isConfigured() || msg.ReAuthenticate {
		m.dialog.CloseDialog(dialog.ModelsID)
		if cmd := m.openAuthenticationDialog(msg.Provider, msg.Model, msg.ModelType); cmd != nil {
			cmds = append(cmds, cmd)
		}
		return tea.Batch(cmds...)
	}

	if err := m.com.Workspace.UpdatePreferredModel(config.ScopeWorkspace, msg.ModelType, msg.Model); err != nil {
		cmds = append(cmds, util.ReportError(err))
	} else {
		if msg.ModelType == config.SelectedModelTypeLarge {
			// Swap the theme live based on the newly selected large
			// model's provider.
			var themeOpt string
			if m.com.Config() != nil && m.com.Config().Options != nil && m.com.Config().Options.TUI != nil {
				themeOpt = m.com.Config().Options.TUI.Theme
			}
			m.applyTheme(styles.Theme(themeOpt, providerID, m.com.Workspace.WorkingDir()))
		}
		if _, ok := cfg.Models[config.SelectedModelTypeSmall]; !ok {
			// Ensure small model is set is unset.
			smallModel := m.com.Workspace.GetDefaultSmallModel(providerID)
			if err := m.com.Workspace.UpdatePreferredModel(config.ScopeWorkspace, config.SelectedModelTypeSmall, smallModel); err != nil {
				cmds = append(cmds, util.ReportError(err))
			}
		}
	}

	cmds = append(cmds, func() tea.Msg {
		if err := m.com.Workspace.UpdateAgentModel(context.TODO()); err != nil {
			return util.ReportError(err)
		}

		var (
			modelType = stringext.Capitalize(string(msg.ModelType))
			modelName = msg.Model.Model
		)
		if catwalkModel := cfg.GetModel(msg.Model.Provider, msg.Model.Model); catwalkModel != nil && catwalkModel.Name != "" {
			modelName = catwalkModel.Name
		}
		modelMsg := fmt.Sprintf("%s model changed to %s", modelType, modelName)

		return util.NewInfoMsg(modelMsg)
	})

	m.dialog.CloseDialog(dialog.APIKeyInputID)
	m.dialog.CloseDialog(dialog.OAuthID)
	m.dialog.CloseDialog(dialog.ModelsID)

	if isOnboarding {
		m.setState(uiLanding, uiFocusEditor)
		// SetupAgents is run by the config store's auto-reload once the
		// first provider makes the config usable, so it is not needed
		// here.
		if err := m.com.Workspace.InitSystemAgent(context.TODO()); err != nil {
			cmds = append(cmds, util.ReportError(err))
		}
	}

	return tea.Batch(cmds...)
}

func (m *UI) openAuthenticationDialog(provider catwalk.Provider, model config.SelectedModel, modelType config.SelectedModelType) tea.Cmd {
	var (
		dlg dialog.Dialog
		cmd tea.Cmd

		isOnboarding = m.state == uiOnboarding
	)

	switch provider.ID {
	case catwalk.InferenceProviderCopilot:
		dlg, cmd = dialog.NewOAuthCopilot(m.com, isOnboarding, provider, model, modelType)
	case catwalk.InferenceProvider("xai"):
		dlg, cmd = dialog.NewOAuthXAI(m.com, isOnboarding, provider, model, modelType)
	default:
		dlg, cmd = dialog.NewAPIKeyInput(m.com, isOnboarding, provider, model, modelType)
	}

	if m.dialog.ContainsDialog(dlg.ID()) {
		m.dialog.BringToFront(dlg.ID())
		return nil
	}

	m.dialog.OpenDialogWithGrace(dlg)
	return cmd
}

func (m *UI) handleKeyPressMsg(msg tea.KeyPressMsg) tea.Cmd {
	var cmds []tea.Cmd

	handleGlobalKeys := func(msg tea.KeyPressMsg) bool {
		switch {
		case key.Matches(msg, m.keyMap.Help):
			m.status.ToggleHelp()
			m.updateLayoutAndSize()
			return true
		case key.Matches(msg, m.keyMap.Commands):
			if cmd := m.openCommandsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Models):
			if cmd := m.openModelsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Sessions):
			if cmd := m.openSessionsDialog(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return true
		case key.Matches(msg, m.keyMap.Chat.Details) && m.isCompact:
			m.detailsOpen = !m.detailsOpen
			m.updateLayoutAndSize()
			return true
		case key.Matches(msg, m.keyMap.Chat.TogglePills):
			if m.state == uiChat && m.hasSession() {
				if cmd := m.togglePillsExpanded(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.PillLeft):
			if m.state == uiChat && m.hasSession() && m.pillsExpanded && m.focus != uiFocusEditor {
				if cmd := m.switchPillSection(-1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
		case key.Matches(msg, m.keyMap.Chat.PillRight):
			if m.state == uiChat && m.hasSession() && m.pillsExpanded && m.focus != uiFocusEditor {
				if cmd := m.switchPillSection(1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				return true
			}
		case key.Matches(msg, m.keyMap.Suspend):
			if m.isAgentBusy() {
				cmds = append(cmds, util.ReportWarn("Agent is busy, please wait..."))
				return true
			}
			cmds = append(cmds, tea.Suspend)
			return true
		case key.Matches(msg, m.keyMap.ToggleYolo):
			yolo := !m.com.Workspace.PermissionSkipRequests()
			m.com.Workspace.PermissionSetSkipRequests(yolo)
			m.setEditorPrompt()
			// Report the enforced state, not the request: with
			// security.disable_yolo pinned, the service refuses the
			// enable and the toggle is a no-op.
			status := "disabled"
			if m.com.Workspace.PermissionSkipRequests() {
				status = "enabled"
			}
			cmds = append(cmds, util.ReportInfo("Yolo mode "+status))
			return true
		}
		return false
	}

	if key.Matches(msg, m.keyMap.Quit) && !m.dialog.ContainsDialog(dialog.QuitID) {
		// Always handle quit keys first
		if cmd := m.openQuitDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}

		return tea.Batch(cmds...)
	}

	// Route all messages to dialog if one is open.
	if m.dialog.HasDialogs() {
		return m.handleDialogMsg(msg)
	}

	// Handle cancel key when agent is busy. Always check before state-specific
	// handlers so Escape can interrupt even when the editor has focus.
	if key.Matches(msg, m.keyMap.Chat.Cancel) {
		if m.isAgentBusy() {
			if cmd := m.cancelAgent(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return tea.Batch(cmds...)
		}
		// If agent is not busy but we're already canceling (stale state),
		// force a cancel anyway — the agent may be stuck.
		if m.isCanceling {
			if cmd := m.cancelAgent(); cmd != nil {
				cmds = append(cmds, cmd)
			}
			return tea.Batch(cmds...)
		}
	}

	switch m.state {
	case uiOnboarding:
		return tea.Batch(cmds...)
	case uiInitialize:
		cmds = append(cmds, m.updateInitializeView(msg)...)
		return tea.Batch(cmds...)
	case uiChat, uiLanding:
		switch m.focus {
		case uiFocusEditor:
			// Handle completions if open.
			if m.completionsOpen {
				isTab := key.Matches(msg, m.keyMap.Tab)
				// A fully typed slash command that has somewhere to run should
				// fire on the first Enter, whether it takes no arguments
				// ('/compact') or comes with them ('/memory review'). Without
				// this bypass the completion popup swallows the keystroke and
				// re-inserts only the highlighted command name, wiping the
				// arguments the user already typed and forcing a second Enter
				// that then runs the bare command.
				if !isTab && key.Matches(msg, m.keyMap.Editor.SendMessage) &&
					m.slashMode && m.isRunnableSlashCommand(strings.TrimSpace(m.textarea.Value())) {
					m.closeCompletions()
				} else {
					// Accepting a completion must behave identically for Tab and
					// Enter, so normalize a Tab keypress into an Enter before it
					// reaches the completions component. This guarantees both keys
					// run the same file/slash/MCP acceptance path (which adds the
					// reference as a context chip) and stops a Tab from ever
					// falling through to the textarea and inserting raw text.
					selection := msg
					if isTab {
						selection = tea.KeyPressMsg{Code: tea.KeyEnter}
					}
					if selMsg, ok := m.completions.Update(selection); ok {
						cmds = append(cmds, m.handleCompletionSelection(selMsg)...)
						return tea.Batch(cmds...)
					}
					// Nothing was there to accept. A Tab must not fall through to
					// the editor's Tab handler (which moves focus to the chat pane),
					// so neutralize it; an Enter is allowed to fall through so the
					// message can still be sent.
					if isTab {
						return tea.Batch(cmds...)
					}
				}
			}

			if ok := m.attachments.Update(msg); ok {
				return tea.Batch(cmds...)
			}

			if key.Matches(msg, m.keyMap.Editor.PreviewAttachment) {
				if len(m.attachments.List()) > 0 {
					cmds = append(cmds, m.openPreviewDialog(m.attachments.List()[0]))
				}
			}

			switch {
			case key.Matches(msg, m.keyMap.Editor.AddImage):
				if !m.currentModelSupportsImages() {
					break
				}
				if cmd := m.openFilesDialog(); cmd != nil {
					cmds = append(cmds, cmd)
				}

			case key.Matches(msg, m.keyMap.Editor.PasteImage):
				if !m.currentModelSupportsImages() {
					cmds = append(cmds, util.ReportInfo("Current model does not support images"))
					break
				}
				cmds = append(cmds, m.pasteImageFromClipboard)

			case key.Matches(msg, m.keyMap.Editor.SendMessage):
				// Honor the send gate only while the agent is busy. The flag
				// is cleared by the chat echo of the submitted message, but
				// that echo can be lost (duplicate-event dedup in
				// appendSessionMessage, session-switch drops, provider
				// restarts). Once the agent is idle a set flag is stale, and
				// blocking Enter here would wedge the input until restart.
				// Rapid duplicate Enters are still blocked because the
				// textarea is cleared on submit.
				if m.userMessageAwaited && m.isAgentBusy() {
					break
				}

				prevHeight := m.textarea.Height()
				value := m.textarea.Value()
				if before, ok := strings.CutSuffix(value, "\\"); ok {
					// If the last character is a backslash, remove it and add a newline.
					m.textarea.SetValue(before)
					if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
						cmds = append(cmds, cmd)
					}
					break
				}

				value = strings.TrimSpace(value)
				if value == "exit" || value == "quit" {
					return m.openQuitDialog()
				}

				if strings.HasPrefix(value, "/") {
					if cmd := m.handleSlashCommand(value); cmd != nil {
						return cmd
					}
					return func() tea.Msg { return nil }
				}

				attachments := m.attachments.List()
				if len(value) == 0 && !message.ContainsTextAttachment(attachments) {
					return nil
				}

				// Mark that we're waiting for the user message to appear in
				// chat, but only when the agent is idle. A prompt sent while the
				// agent is busy is queued and will not echo into the chat until
				// the current turn ends; latching the flag then would swallow
				// every later Enter and never clear if the queued prompt is
				// discarded. Rapid duplicate Enters are still blocked because the
				// textarea is cleared on submit below.
				m.userMessageAwaited = !m.isAgentBusy()
				m.attachments.Reset()

				m.randomizePlaceholders()
				m.historyReset()

				// Clear the prompt immediately on submit. The normal flow relies
				// on the user message echoing back into the chat to clear the
				// textarea, but that echo never arrives for a prompt that is
				// queued while the agent is mid-turn, so the text would linger
				// and a second Enter would re-queue the very same message. The
				// chat-echo clear below stays as a safety net but now only fires
				// when the box is still empty, so it never wipes a fresh draft.
				m.textarea.Reset()
				if cmd := m.handleTextareaHeightChange(prevHeight); cmd != nil {
					cmds = append(cmds, cmd)
				}
				m.closeCompletions()

				return tea.Batch(append(cmds, m.sendMessage(value, attachments...), m.loadPromptHistory())...)
			case key.Matches(msg, m.keyMap.Chat.NewSession):
				if !m.hasSession() {
					break
				}
				if m.isAgentBusy() {
					cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before starting a new session..."))
					break
				}
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Tab):
				if m.state != uiLanding {
					m.setState(m.state, uiFocusMain)
					m.textarea.Blur()
					m.chat.Focus()
					m.chat.SetSelected(m.chat.Len() - 1)
				}
			case key.Matches(msg, m.keyMap.Editor.OpenEditor):
				if m.isAgentBusy() {
					cmds = append(cmds, util.ReportWarn("Agent is working, please wait..."))
					break
				}
				cmds = append(cmds, m.openEditor(m.textarea.Value()))
			case key.Matches(msg, m.keyMap.Editor.Newline):
				prevHeight := m.textarea.Height()
				m.textarea.InsertRune('\n')
				m.closeCompletions()
				cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))
			case key.Matches(msg, m.keyMap.Editor.HistoryPrev):
				cmd := m.handleHistoryUp(msg)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.HistoryNext):
				cmd := m.handleHistoryDown(msg)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.Escape):
				if m.slashMode {
					m.slashMode = false
					m.textarea.Reset()
					m.closeCompletions()
					return tea.Sequence(cmds...)
				}
				cmd := m.handleHistoryEscape(msg)
				if cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Editor.ClearPrompt):
				m.slashMode = false
				m.textarea.Reset()
				m.attachments.Reset()
				m.closeCompletions()
			default:
				if handleGlobalKeys(msg) {
					// Handle global keys first before passing to textarea.
					break
				}

				// Check for @ trigger before passing to textarea.
				curValue := m.textarea.Value()
				curIdx := len(curValue)

				// Trigger completions on @.
				if msg.String() == "@" && !m.completionsOpen {
					// Only show if beginning of prompt or after whitespace.
					if curIdx == 0 || (curIdx > 0 && isWhitespace(curValue[curIdx-1])) {
						m.completionsOpen = true
						m.completionsQuery = ""
						m.completionsStartIndex = curIdx
						m.completionsPositionStart = m.completionsPosition()
						depth, limit := m.com.Config().Options.TUI.Completions.Limits()
						cmds = append(cmds, m.completions.Open(depth, limit))
					}
				}

				// Trigger slash command completions on /.
				// Enter slash command mode when / is typed at position 0 (empty input).
				if msg.String() == "/" && !m.completionsOpen {
					// Only enter slash mode at beginning of empty prompt.
					if curIdx == 0 {
						m.slashMode = true
						// Build list of slash commands for completion.
						slashCmds := make([]completions.SlashCommandValue, 0, len(commands.GetSlashCommands()))
						for _, cmd := range commands.GetSlashCommands() {
							slashCmds = append(slashCmds, completions.SlashCommandValue{
								Name:        cmd.Name,
								Description: cmd.Description,
							})
						}
						m.completionsOpen = true
						m.completionsQuery = ""
						m.completionsStartIndex = curIdx
						m.completionsPositionStart = m.completionsPosition()
						m.completions.SetSlashCommands(slashCmds)
					}
				}

				// remove the details if they are open when user starts typing
				if m.detailsOpen {
					m.detailsOpen = false
					m.updateLayoutAndSize()
				}

				prevHeight := m.textarea.Height()
				cmds = append(cmds, m.updateTextareaWithPrevHeight(msg, prevHeight))

				// Exit slash mode if the input no longer starts with "/".
				if m.slashMode && !strings.HasPrefix(m.textarea.Value(), "/") {
					m.slashMode = false
					m.closeCompletions()
				}

				// Any text modification becomes the current draft.
				m.updateHistoryDraft(curValue)

				// After updating textarea, check if we need to filter completions.
				// Skip filtering on the initial @ keystroke since items are loading async.
				if m.completionsOpen && msg.String() != "@" && msg.String() != "/" {
					newValue := m.textarea.Value()
					newIdx := len(newValue)

					// Close completions if cursor moved before start.
					if newIdx <= m.completionsStartIndex {
						m.closeCompletions()
					} else if msg.String() == "space" {
						// Close on space.
						m.closeCompletions()
					} else {
						// Extract current word and filter.
						word := m.textareaWord()
						if strings.HasPrefix(word, "@") {
							m.completionsQuery = word[1:]
							m.completions.Filter(m.completionsQuery)
						} else if strings.HasPrefix(word, "/") {
							m.completionsQuery = word[1:]
							m.completions.Filter(m.completionsQuery)
						} else if m.completionsOpen {
							m.closeCompletions()
						}
					}
				}
			}
		case uiFocusMain:
			switch {
			case key.Matches(msg, m.keyMap.Tab):
				m.focus = uiFocusEditor
				cmds = append(cmds, m.textarea.Focus())
				m.chat.Blur()
			case key.Matches(msg, m.keyMap.Chat.NewSession):
				if !m.hasSession() {
					break
				}
				if m.isAgentBusy() {
					cmds = append(cmds, util.ReportWarn("Agent is busy, please wait before starting a new session..."))
					break
				}
				m.focus = uiFocusEditor
				if cmd := m.newSession(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Chat.Expand):
				m.chat.ToggleExpandedSelectedItem()
			case key.Matches(msg, m.keyMap.Chat.Up):
				if cmd := m.chat.ScrollByAndAnimate(-1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				if !m.chat.SelectedItemInView() {
					m.chat.SelectPrev()
					if cmd := m.chat.ScrollToSelectedAndAnimate(); cmd != nil {
						cmds = append(cmds, cmd)
					}
				}
			case key.Matches(msg, m.keyMap.Chat.Down):
				if cmd := m.chat.ScrollByAndAnimate(1); cmd != nil {
					cmds = append(cmds, cmd)
				}
				if !m.chat.SelectedItemInView() {
					m.chat.SelectNext()
					if cmd := m.chat.ScrollToSelectedAndAnimate(); cmd != nil {
						cmds = append(cmds, cmd)
					}
				}
			case key.Matches(msg, m.keyMap.Chat.UpOneItem):
				m.chat.SelectPrev()
				if cmd := m.chat.ScrollToSelectedAndAnimate(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Chat.DownOneItem):
				m.chat.SelectNext()
				if cmd := m.chat.ScrollToSelectedAndAnimate(); cmd != nil {
					cmds = append(cmds, cmd)
				}
			case key.Matches(msg, m.keyMap.Chat.HalfPageUp):
				if cmd := m.chat.ScrollByAndAnimate(-m.chat.Height() / 2); cmd != nil {
					cmds = append(cmds, cmd)
				}
				m.chat.SelectFirstInView()
			case key.Matches(msg, m.keyMap.Chat.HalfPageDown):
				if cmd := m.chat.ScrollByAndAnimate(m.chat.Height() / 2); cmd != nil {
					cmds = append(cmds, cmd)
				}
				m.chat.SelectLastInView()
			case key.Matches(msg, m.keyMap.Chat.PageUp):
				if cmd := m.chat.ScrollByAndAnimate(-m.chat.Height()); cmd != nil {
					cmds = append(cmds, cmd)
				}
				m.chat.SelectFirstInView()
			case key.Matches(msg, m.keyMap.Chat.PageDown):
				if cmd := m.chat.ScrollByAndAnimate(m.chat.Height()); cmd != nil {
					cmds = append(cmds, cmd)
				}
				m.chat.SelectLastInView()
			case key.Matches(msg, m.keyMap.Chat.Home):
				if cmd := m.chat.ScrollToTopAndAnimate(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				m.chat.SelectFirst()
			case key.Matches(msg, m.keyMap.Chat.End):
				if cmd := m.chat.ScrollToBottomAndAnimate(); cmd != nil {
					cmds = append(cmds, cmd)
				}
				m.chat.SelectLast()
			default:
				if ok, cmd := m.chat.HandleKeyMsg(msg); ok {
					cmds = append(cmds, cmd)
				} else {
					handleGlobalKeys(msg)
				}
			}
		default:
			handleGlobalKeys(msg)
		}
	default:
		handleGlobalKeys(msg)
	}

	return tea.Sequence(cmds...)
}

// drawHeader draws the header section of the UI.
func (m *UI) drawHeader(scr uv.Screen, area uv.Rectangle) {
	m.header.drawHeader(
		scr,
		area,
		m.session,
		m.isCompact,
		m.detailsOpen,
		area.Dx(),
		nil, // hyperCredits removed
		m.currentGoal,
	)
}

// Draw implements [uv.Drawable] and draws the UI model.
func (m *UI) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	layout := m.generateLayout(area.Dx(), area.Dy())

	if m.layout != layout {
		m.layout = layout
		m.updateSize()
	}

	// Clear the screen first
	screen.Clear(scr)

	switch m.state {
	case uiOnboarding:
		m.drawHeader(scr, layout.header)

		// NOTE: Onboarding flow will be rendered as dialogs below, but
		// positioned at the bottom left of the screen.

	case uiInitialize:
		m.drawHeader(scr, layout.header)

		main := uv.NewStyledString(m.initializeView())
		main.Draw(scr, layout.main)

	case uiLanding:
		m.drawHeader(scr, layout.header)
		main := uv.NewStyledString(m.landingView())
		main.Draw(scr, layout.main)

		editor := uv.NewStyledString(m.renderEditorView(scr.Bounds().Dx()))
		editor.Draw(scr, layout.editor)

	case uiChat:
		if m.isCompact {
			m.drawHeader(scr, layout.header)
		} else {
			m.drawSidebar(scr, layout.sidebar)
		}

		m.chat.Draw(scr, layout.main)
		if layout.pills.Dy() > 0 && m.pillsView != "" {
			uv.NewStyledString(m.pillsView).Draw(scr, layout.pills)
		}

		editorWidth := scr.Bounds().Dx()
		if !m.isCompact {
			editorWidth -= layout.sidebar.Dx()
		}
		editor := uv.NewStyledString(m.renderEditorView(editorWidth))
		editor.Draw(scr, layout.editor)

		// Draw details overlay in compact mode when open
		if m.isCompact && m.detailsOpen {
			m.drawSessionDetails(scr, layout.sessionDetails)
		}
	}

	isOnboarding := m.state == uiOnboarding

	// Add status and help layer
	m.status.SetHideHelp(isOnboarding)
	m.status.Draw(scr, layout.status)

	// Draw completions popup if open
	if !isOnboarding && m.completionsOpen && m.completions.HasItems() {
		w, h := m.completions.Size()
		x := m.completionsPositionStart.X
		y := m.completionsPositionStart.Y - h

		screenW := area.Dx()
		if x+w > screenW {
			x = screenW - w
		}
		x = max(0, x)
		y = max(0, y+1) // Offset for attachments row

		completionsView := uv.NewStyledString(m.completions.Render())
		completionsView.Draw(scr, image.Rectangle{
			Min: image.Pt(x, y),
			Max: image.Pt(x+w, y+h),
		})
	}

	// Debugging rendering (visually see when the tui rerenders)
	if os.Getenv("PHOSPHOR_UI_DEBUG") == "true" {
		debugView := lipgloss.NewStyle().Background(lipgloss.ANSIColor(rand.Intn(256))).Width(4).Height(2)
		debug := uv.NewStyledString(debugView.String())
		debug.Draw(scr, image.Rectangle{
			Min: image.Pt(4, 1),
			Max: image.Pt(8, 3),
		})
	}

	// This needs to come last to overlay on top of everything. We always pass
	// the full screen bounds because the dialogs will position themselves
	// accordingly.
	if m.dialog.HasDialogs() {
		return m.dialog.Draw(scr, scr.Bounds())
	}

	switch m.focus {
	case uiFocusEditor:
		if m.layout.editor.Dy() <= 0 {
			// Don't show cursor if editor is not visible
			return nil
		}
		if m.detailsOpen && m.isCompact {
			// Don't show cursor if details overlay is open
			return nil
		}

		if m.textarea.Focused() {
			// Cursor is nil when the textarea uses its virtual (in-content)
			// cursor instead of the terminal's real one.
			if cur := m.textarea.Cursor(); cur != nil {
				cur.X++                            // Adjust for app margins
				cur.Y += m.layout.editor.Min.Y + 1 // Offset for attachments row
				return cur
			}
		}
	}
	return nil
}

// View renders the UI model's view.
func (m *UI) View() tea.View {
	var v tea.View
	v.AltScreen = true
	if !m.isTransparent {
		v.BackgroundColor = m.com.Styles.Background
	}
	v.MouseMode = tea.MouseModeCellMotion
	v.ReportFocus = m.caps.ReportFocusEvents
	v.WindowTitle = "phosphor " + home.Short(m.com.Workspace.WorkingDir())

	canvas := uv.NewScreenBuffer(m.width, m.height)
	v.Cursor = m.Draw(canvas, canvas.Bounds())

	content := strings.ReplaceAll(canvas.Render(), "\r\n", "\n") // normalize newlines
	contentLines := strings.Split(content, "\n")
	for i, line := range contentLines {
		// Trim trailing spaces for concise rendering
		contentLines[i] = strings.TrimRight(line, " ")
	}

	content = strings.Join(contentLines, "\n")

	v.Content = content
	if m.progressBarEnabled && m.sendProgressBar && m.isAgentBusy() {
		// HACK: use a random percentage to prevent ghostty from hiding it
		// after a timeout.
		v.ProgressBar = tea.NewProgressBar(tea.ProgressBarIndeterminate, rand.Intn(100))
	}

	return v
}

// ShortHelp implements [help.KeyMap].
func (m *UI) ShortHelp() []key.Binding {
	var binds []key.Binding
	k := &m.keyMap
	tab := k.Tab
	commands := k.Commands

	switch m.state {
	case uiInitialize:
		binds = append(binds, k.Quit)
	case uiChat:
		// Show cancel binding if agent is busy.
		if m.isAgentBusy() {
			cancelBinding := k.Chat.Cancel
			if m.isCanceling {
				cancelBinding.SetHelp("esc", "press again to cancel")
			} else if m.com.Workspace.AgentQueuedPrompts(m.session.ID) > 0 {
				cancelBinding.SetHelp("esc", "clear queue")
			}
			binds = append(binds, cancelBinding)
		}

		if m.focus == uiFocusEditor {
			tab.SetHelp("tab", "focus chat")
		} else {
			tab.SetHelp("tab", "focus editor")
		}

		binds = append(
			binds,
			tab,
			commands,
			k.ToggleYolo,
		)

		switch m.focus {
		case uiFocusEditor:
			binds = append(
				binds,
				k.Editor.Newline,
			)
		case uiFocusMain:
			binds = append(
				binds,
				k.Chat.UpDown,
				k.Chat.UpDownOneItem,
				k.Chat.PageUp,
				k.Chat.PageDown,
				k.Chat.Copy,
			)
			if m.pillsExpanded && hasIncompleteTodos(m.session.Todos) && m.promptQueue > 0 {
				binds = append(binds, k.Chat.PillLeft)
			}
		}
	default:
		// TODO: other states
		// if m.session == nil {
		// no session selected
		binds = append(
			binds,
			commands,
			k.Editor.Newline,
		)
	}

	binds = append(
		binds,
		k.Quit,
		k.Help,
	)

	return binds
}

// FullHelp implements [help.KeyMap].
func (m *UI) FullHelp() [][]key.Binding {
	var binds [][]key.Binding
	k := &m.keyMap
	help := k.Help
	help.SetHelp("ctrl+g", "less")
	hasAttachments := len(m.attachments.List()) > 0
	hasSession := m.hasSession()
	commands := k.Commands

	switch m.state {
	case uiInitialize:
		binds = append(binds,
			[]key.Binding{
				k.Quit,
			})
	case uiChat:
		// Show cancel binding if agent is busy.
		if m.isAgentBusy() {
			cancelBinding := k.Chat.Cancel
			if m.isCanceling {
				cancelBinding.SetHelp("esc", "press again to cancel")
			} else if m.com.Workspace.AgentQueuedPrompts(m.session.ID) > 0 {
				cancelBinding.SetHelp("esc", "clear queue")
			}
			binds = append(binds, []key.Binding{cancelBinding})
		}

		mainBinds := []key.Binding{}
		tab := k.Tab
		if m.focus == uiFocusEditor {
			tab.SetHelp("tab", "focus chat")
		} else {
			tab.SetHelp("tab", "focus editor")
		}

		mainBinds = append(
			mainBinds,
			tab,
			commands,
			k.Sessions,
			k.ToggleYolo,
		)
		if hasSession {
			mainBinds = append(mainBinds, k.Chat.NewSession)
		}

		binds = append(binds, mainBinds)

		switch m.focus {
		case uiFocusEditor:
			editorBinds := []key.Binding{
				k.Editor.Newline,
				k.Editor.MentionFile,
				k.Editor.OpenEditor,
			}
			if m.currentModelSupportsImages() {
				editorBinds = append(editorBinds, k.Editor.AddImage, k.Editor.PasteImage)
			}
			binds = append(binds, editorBinds)
			if hasAttachments {
				binds = append(
					binds,
					[]key.Binding{
						k.Editor.AttachmentDeleteMode,
						k.Editor.DeleteAllAttachments,
						k.Editor.PreviewAttachment,
						k.Editor.Escape,
					},
				)
			}
		case uiFocusMain:
			binds = append(
				binds,
				[]key.Binding{
					k.Chat.UpDown,
					k.Chat.UpDownOneItem,
					k.Chat.PageUp,
					k.Chat.PageDown,
				},
				[]key.Binding{
					k.Chat.HalfPageUp,
					k.Chat.HalfPageDown,
					k.Chat.Home,
					k.Chat.End,
				},
				[]key.Binding{
					k.Chat.Copy,
					k.Chat.ClearHighlight,
				},
			)
			if m.pillsExpanded && hasIncompleteTodos(m.session.Todos) && m.promptQueue > 0 {
				binds = append(binds, []key.Binding{k.Chat.PillLeft})
			}
		}
	default:
		if m.session == nil {
			// no session selected
			binds = append(
				binds,
				[]key.Binding{
					commands,
					k.Models,
					k.Sessions,
					k.ToggleYolo,
				},
			)
			editorBinds := []key.Binding{
				k.Editor.Newline,
				k.Editor.MentionFile,
				k.Editor.OpenEditor,
			}
			if m.currentModelSupportsImages() {
				editorBinds = append(editorBinds, k.Editor.AddImage, k.Editor.PasteImage)
			}
			binds = append(binds, editorBinds)
			if hasAttachments {
				binds = append(
					binds,
					[]key.Binding{
						k.Editor.AttachmentDeleteMode,
						k.Editor.DeleteAllAttachments,
						k.Editor.PreviewAttachment,
						k.Editor.Escape,
					},
				)
			}
		}
	}

	binds = append(
		binds,
		[]key.Binding{
			help,
			k.Quit,
			k.Models,
			k.Editor.ClearPrompt,
		},
	)

	return binds
}

func (m *UI) currentModelSupportsImages() bool {
	cfg := m.com.Config()
	if cfg == nil {
		return false
	}
	agentCfg, ok := cfg.Agents[config.AgentSystem]
	if !ok {
		return false
	}
	model := cfg.GetModelByType(agentCfg.Model)
	return model != nil && model.SupportsImages
}

// toggleCompactMode toggles compact mode between uiChat and uiChatCompact states.
func (m *UI) toggleCompactMode() tea.Cmd {
	m.forceCompactMode = !m.forceCompactMode

	err := m.com.Workspace.SetCompactMode(config.ScopeGlobal, m.forceCompactMode)
	if err != nil {
		return util.ReportError(err)
	}

	m.updateLayoutAndSize()

	return nil
}

// thinkingVisible reads the current thinking display setting. The default is
// false, which also covers a config that was never loaded or that predates
// the option, so thinking stays hidden unless the user opted in.
func (m *UI) thinkingVisible() bool {
	cfg := m.com.Config()
	if cfg == nil || cfg.Options == nil {
		return false
	}
	return cfg.Options.TUI.ThinkingVisible()
}

// restoreOmittedAssistantItems inserts assistant items that extraction
// skipped (their message had no visible content when thinking was hidden) but
// that the current settings render. Items already in the chat are left
// untouched, preserving selection and expansion state. It reads from the
// loaded message state rather than the database, so it performs no I/O in
// `Update`.
func (m *UI) restoreOmittedAssistantItems() {
	if m.session == nil {
		return
	}
	byID := make(map[string]*message.Message, len(m.allSessionMessages))
	ptrs := make([]*message.Message, len(m.allSessionMessages))
	for i := range m.allSessionMessages {
		byID[m.allSessionMessages[i].ID] = &m.allSessionMessages[i]
		ptrs[i] = &m.allSessionMessages[i]
	}
	toolResults := chat.BuildToolResultMap(ptrs)
	// Scan the current list state each pass and restart at the inserted
	// assistant item: insertions shift every later index, so a fixed-range
	// loop would skip the next candidate after the first insertion.
	for pos := 0; pos < m.chat.Len(); pos++ {
		item, ok := m.chat.ItemAt(pos).(chat.ToolMessageItem)
		if !ok {
			continue
		}
		assistantID := item.MessageID()
		if assistantID == "" || m.chat.MessageItem(assistantID) != nil {
			continue
		}
		assistantMsg := byID[assistantID]
		if assistantMsg == nil || !chat.ShouldRenderAssistantMessage(assistantMsg, m.thinkingVisible()) {
			continue
		}
		assistantItem := chat.NewAssistantMessageItem(m.com.Styles, assistantMsg)
		if assistant, ok := assistantItem.(*chat.AssistantMessageItem); ok {
			assistant.SetThinkingVisible(m.thinkingVisible())
			// The pill reads the same stored results the tool items render,
			// exactly as load-time extraction does, so a restored message is
			// not silently missing its memory provenance.
			var results []message.ToolResult
			for _, tc := range assistantMsg.ToolCalls() {
				if tr, ok := toolResults[tc.ID]; ok {
					results = append(results, tr)
				}
			}
			if sources := memoryui.SourcesFromResults(results); len(sources) > 0 {
				assistant.SetMemorySources(sources)
			}
		}
		m.chat.InsertMessagesAt(pos, assistantItem)
		// pos now holds the inserted assistant item; the tool item sits at
		// pos+1. The next scan pass starts at pos and only sees already
		// restored assistants (and the untouched tool item), so progress
		// is guaranteed and no candidate is skipped.
		pos--
	}
}

// persistConfigField writes a single config field to disk off the update
// loop. The live value is applied to the in-memory config synchronously in
// `Update`; only the persistence is deferred, per the no-I/O-in-Update rule.
func (m *UI) persistConfigField(scope config.Scope, key string, value any) tea.Cmd {
	return func() tea.Msg {
		if err := m.com.Workspace.SetConfigField(scope, key, value); err != nil {
			return util.NewErrorMsg(err)
		}
		return nil
	}
}

// toolOutputModeFor resolves the result body display mode and short-mode line
// cap for a tool from the current config. It is display-only: results stay in
// stored messages and in the model context regardless of the mode.
func (m *UI) toolOutputModeFor(tool string) (config.ToolOutputMode, int) {
	cfg := m.com.Config()
	if cfg == nil || cfg.Options == nil {
		return config.DefaultToolOutputMode, 0
	}
	return cfg.Options.TUI.ToolOutput.ModeFor(tool), cfg.Options.TUI.ToolOutput.LineLimit()
}

// applyToolOutputMode sets the result body display mode for one tool (an empty
// tool name sets the default for all tools), persists the choice, and updates
// the tool items already in the chat list in place.
func (m *UI) applyToolOutputMode(tool string, mode config.ToolOutputMode) tea.Cmd {
	cfg := m.com.Config()
	if cfg == nil || cfg.Options == nil {
		return util.ReportWarn("Config not loaded")
	}
	if cfg.Options.TUI == nil {
		cfg.Options.TUI = &config.TUIOptions{}
	}
	if cfg.Options.TUI.ToolOutput == nil {
		cfg.Options.TUI.ToolOutput = &config.ToolOutput{}
	}
	var key string
	if tool == "" {
		cfg.Options.TUI.ToolOutput.Default = mode
		key = "options.tui.tool_output.default"
	} else {
		if cfg.Options.TUI.ToolOutput.PerTool == nil {
			cfg.Options.TUI.ToolOutput.PerTool = make(map[string]config.ToolOutputMode)
		}
		cfg.Options.TUI.ToolOutput.PerTool[tool] = mode
		key = "options.tui.tool_output.per_tool." + tool
	}

	for i := range m.chat.Len() {
		if item, ok := m.chat.ItemAt(i).(chat.ToolMessageItem); ok {
			toolMode, toolLimit := m.toolOutputModeFor(item.ToolCall().Name)
			item.SetOutputMode(toolMode, toolLimit)
		}
	}

	label := "all tools"
	if tool != "" {
		label = tool
	}
	return tea.Batch(
		m.persistConfigField(config.ScopeGlobal, key, string(mode)),
		util.ReportInfo("Tool output for "+label+" set to "+string(mode)),
	)
}

// applyToolOutputLimit sets the short-mode line cap for tool output, persists
// it, and updates the tool items already in the chat list in place.
func (m *UI) applyToolOutputLimit(limit int) tea.Cmd {
	cfg := m.com.Config()
	if cfg == nil || cfg.Options == nil {
		return util.ReportWarn("Config not loaded")
	}
	if cfg.Options.TUI == nil {
		cfg.Options.TUI = &config.TUIOptions{}
	}
	if cfg.Options.TUI.ToolOutput == nil {
		cfg.Options.TUI.ToolOutput = &config.ToolOutput{}
	}
	cfg.Options.TUI.ToolOutput.Limit = &limit

	for i := range m.chat.Len() {
		if item, ok := m.chat.ItemAt(i).(chat.ToolMessageItem); ok {
			toolMode, toolLimit := m.toolOutputModeFor(item.ToolCall().Name)
			item.SetOutputMode(toolMode, toolLimit)
		}
	}

	return tea.Batch(
		m.persistConfigField(config.ScopeGlobal, "options.tui.tool_output.limit", limit),
		util.ReportInfo("Short tool output line limit set to "+strconv.Itoa(limit)),
	)
}

// updateLayoutAndSize updates the layout and sizes of UI components.
func (m *UI) updateLayoutAndSize() {
	pillsHeight := m.pillsAreaHeight()
	if m.width == m.cachedWidth &&
		m.height == m.cachedHeight &&
		m.textarea.Height() == m.cachedTextareaHeight &&
		m.state == m.cachedState &&
		pillsHeight == m.cachedPillsHeight &&
		m.forceCompactMode == m.cachedForceCompactMode {
		return
	}
	m.cachedWidth = m.width
	m.cachedHeight = m.height
	m.cachedTextareaHeight = m.textarea.Height()
	m.cachedState = m.state
	m.cachedPillsHeight = pillsHeight
	m.cachedForceCompactMode = m.forceCompactMode

	// Determine if we should be in compact mode
	if m.state == uiChat {
		if m.forceCompactMode {
			m.isCompact = true
		} else if m.width < compactModeWidthBreakpoint || m.height < compactModeHeightBreakpoint {
			m.isCompact = true
		} else {
			m.isCompact = false
		}
	}

	// First pass sizes components from the current textarea height.
	m.layout = m.generateLayout(m.width, m.height)
	prevHeight := m.textarea.Height()
	m.updateSize()

	// SetWidth can change textarea height due to soft-wrap recalculation.
	// If that happens, run one reconciliation pass with the new height.
	if m.textarea.Height() != prevHeight {
		m.layout = m.generateLayout(m.width, m.height)
		m.updateSize()
	}
}

// handleTextareaHeightChange checks whether the textarea height changed and,
// if so, recalculates the layout. When the chat is in follow mode it keeps
// the view scrolled to the bottom. The returned command, if non-nil, must be
// batched by the caller.
func (m *UI) handleTextareaHeightChange(prevHeight int) tea.Cmd {
	if m.textarea.Height() == prevHeight {
		return nil
	}
	m.updateLayoutAndSize()
	if m.state == uiChat && m.chat.Follow() {
		return m.chat.ScrollToBottomAndAnimate()
	}
	return nil
}

// updateTextarea updates the textarea for msg and then reconciles layout if
// the textarea height changed as a result.
func (m *UI) updateTextarea(msg tea.Msg) tea.Cmd {
	return m.updateTextareaWithPrevHeight(msg, m.textarea.Height())
}

// updateTextareaWithPrevHeight is for cases when the height of the layout may
// have changed.
//
// Particularly, it's for cases where the textarea changes before
// textarea.Update is called (for example, SetValue, Reset, and InsertRune). We
// pass the height from before those changes took place so we can compare
// "before" vs "after" sizing and recalculate the layout if the textarea grew
// or shrank.
func (m *UI) updateTextareaWithPrevHeight(msg tea.Msg, prevHeight int) tea.Cmd {
	ta, cmd := m.textarea.Update(msg)
	m.textarea = ta
	return tea.Batch(cmd, m.handleTextareaHeightChange(prevHeight))
}

// updateSize updates the sizes of UI components based on the current layout.
func (m *UI) updateSize() {
	// Set status width
	m.status.SetWidth(m.layout.status.Dx())

	m.chat.SetSize(m.layout.main.Dx(), m.layout.main.Dy())
	m.textarea.MaxHeight = TextareaMaxHeight
	m.textarea.SetWidth(m.layout.editor.Dx())
	m.renderPills()

	// Handle different app states
	switch m.state {
	case uiChat:
		if !m.isCompact {
			m.cacheSidebarLogo(m.layout.sidebar.Dx())
		}
	}
}

// generateLayout calculates the layout rectangles for all UI components based
// on the current UI state and terminal dimensions.
func (m *UI) generateLayout(w, h int) uiLayout {
	// The screen area we're working with
	area := image.Rect(0, 0, w, h)

	// The help height
	helpHeight := 1
	// The editor height: textarea height + margin for attachments and bottom spacing.
	editorHeight := m.textarea.Height() + editorHeightMargin
	// The sidebar width
	sidebarWidth := 34
	// The header height
	landingHeaderHeight := 12
	if m.state == uiLanding || m.state == uiInitialize || m.state == uiOnboarding {
		logoH := logo.LogoHeight(m.com.Styles.LogoConfig.AppTitle, m.com.Styles.LogoConfig.FigletFont)
		landingHeaderHeight = logoH + 3
	}

	var helpKeyMap help.KeyMap = m
	if m.status != nil && m.status.ShowingAll() {
		for _, row := range helpKeyMap.FullHelp() {
			helpHeight = max(helpHeight, len(row))
		}
	}

	// Add app margins
	var appRect, helpRect image.Rectangle
	layout.Vertical(
		layout.Len(area.Dy()-helpHeight),
		layout.Fill(1),
	).Split(area).Assign(&appRect, &helpRect)
	appRect.Min.Y += 1
	appRect.Max.Y -= 1
	helpRect.Min.Y -= 1
	appRect.Min.X += 1
	appRect.Max.X -= 1

	if slices.Contains([]uiState{uiOnboarding, uiInitialize, uiLanding}, m.state) {
		// extra padding on left and right for these states
		appRect.Min.X += 1
		appRect.Max.X -= 1
	}

	uiLayout := uiLayout{
		area:   area,
		status: helpRect,
	}

	// Handle different app states
	switch m.state {
	case uiOnboarding, uiInitialize:
		// Layout
		//
		// header
		// ------
		// main
		// ------
		// help

		var headerRect, mainRect image.Rectangle
		layout.Vertical(
			layout.Len(landingHeaderHeight),
			layout.Fill(1),
		).Split(appRect).Assign(&headerRect, &mainRect)
		uiLayout.header = headerRect
		uiLayout.main = mainRect

	case uiLanding:
		// Layout
		//
		// header
		// ------
		// main
		// ------
		// editor
		// ------
		// help
		var headerRect, mainRect image.Rectangle
		layout.Vertical(
			layout.Len(landingHeaderHeight),
			layout.Fill(1),
		).Split(appRect).Assign(&headerRect, &mainRect)
		var editorRect image.Rectangle
		layout.Vertical(
			layout.Len(mainRect.Dy()-editorHeight),
			layout.Fill(1),
		).Split(mainRect).Assign(&mainRect, &editorRect)
		// Remove extra padding from editor (but keep it for header and main)
		editorRect.Min.X -= 1
		editorRect.Max.X += 1
		uiLayout.header = headerRect
		uiLayout.main = mainRect
		uiLayout.editor = editorRect

	case uiChat:
		if m.isCompact {
			// Layout
			//
			// compact-header
			// ------
			// main
			// ------
			// editor
			// ------
			// help
			const compactHeaderHeight = 1
			var headerRect, mainRect image.Rectangle
			layout.Vertical(
				layout.Len(compactHeaderHeight),
				layout.Fill(1),
			).Split(appRect).Assign(&headerRect, &mainRect)
			detailsHeight := min(sessionDetailsMaxHeight, area.Dy()-1) // One row for the header
			var sessionDetailsArea image.Rectangle
			layout.Vertical(
				layout.Len(detailsHeight),
				layout.Fill(1),
			).Split(appRect).Assign(&sessionDetailsArea, new(image.Rectangle))
			uiLayout.sessionDetails = sessionDetailsArea
			uiLayout.sessionDetails.Min.Y += compactHeaderHeight // adjust for header
			// Add one line gap between header and main content
			mainRect.Min.Y += 1
			var editorRect image.Rectangle
			layout.Vertical(
				layout.Len(mainRect.Dy()-editorHeight),
				layout.Fill(1),
			).Split(mainRect).Assign(&mainRect, &editorRect)
			mainRect.Max.X -= 1 // Add padding right
			uiLayout.header = headerRect
			pillsHeight := m.pillsAreaHeight()
			if pillsHeight > 0 {
				pillsHeight = min(pillsHeight, mainRect.Dy())
				var chatRect, pillsRect image.Rectangle
				layout.Vertical(
					layout.Len(mainRect.Dy()-pillsHeight),
					layout.Fill(1),
				).Split(mainRect).Assign(&chatRect, &pillsRect)
				uiLayout.main = chatRect
				uiLayout.pills = pillsRect
			} else {
				uiLayout.main = mainRect
			}
			// Add bottom margin to main
			uiLayout.main.Max.Y -= 1
			uiLayout.editor = editorRect
		} else {
			// Layout
			//
			// ------|---
			// main  |
			// ------| side
			// editor|
			// ----------
			// help

			var mainRect, sideRect image.Rectangle
			layout.Horizontal(
				layout.Len(appRect.Dx()-sidebarWidth),
				layout.Fill(1),
			).Split(appRect).Assign(&mainRect, &sideRect)
			// Add padding left
			sideRect.Min.X += 1
			var editorRect image.Rectangle
			layout.Vertical(
				layout.Len(mainRect.Dy()-editorHeight),
				layout.Fill(1),
			).Split(mainRect).Assign(&mainRect, &editorRect)
			mainRect.Max.X -= 1 // Add padding right
			uiLayout.sidebar = sideRect
			pillsHeight := m.pillsAreaHeight()
			if pillsHeight > 0 {
				pillsHeight = min(pillsHeight, mainRect.Dy())
				var chatRect, pillsRect image.Rectangle
				layout.Vertical(
					layout.Len(mainRect.Dy()-pillsHeight),
					layout.Fill(1),
				).Split(mainRect).Assign(&chatRect, &pillsRect)
				uiLayout.main = chatRect
				uiLayout.pills = pillsRect
			} else {
				uiLayout.main = mainRect
			}
			// Add bottom margin to main
			uiLayout.main.Max.Y -= 1
			uiLayout.editor = editorRect
		}
	}

	return uiLayout
}

// uiLayout defines the positioning of UI elements.
type uiLayout struct {
	// area is the overall available area.
	area uv.Rectangle

	// header is the header shown in special cases
	// e.x when the sidebar is collapsed
	// or when in the landing page
	// or in init/config
	header uv.Rectangle

	// main is the area for the main pane. (e.x chat, configure, landing)
	main uv.Rectangle

	// pills is the area for the pills panel.
	pills uv.Rectangle

	// editor is the area for the editor pane.
	editor uv.Rectangle

	// sidebar is the area for the sidebar.
	sidebar uv.Rectangle

	// status is the area for the status view.
	status uv.Rectangle

	// session details is the area for the session details overlay in compact mode.
	sessionDetails uv.Rectangle
}

func (m *UI) openEditor(value string) tea.Cmd {
	tmpfile, err := os.CreateTemp("", "msg_*.md")
	if err != nil {
		return util.ReportError(err)
	}
	tmpPath := tmpfile.Name()
	defer tmpfile.Close() //nolint:errcheck
	if _, err := tmpfile.WriteString(value); err != nil {
		return util.ReportError(err)
	}
	cmd, err := editor.Command(
		"phosphor",
		tmpPath,
		editor.AtPosition(
			m.textarea.Line()+1,
			m.textarea.Column()+1,
		),
	)
	if err != nil {
		return util.ReportError(err)
	}
	return tea.ExecProcess(cmd, func(err error) tea.Msg {
		defer func() {
			_ = os.Remove(tmpPath)
		}()

		if err != nil {
			return util.ReportError(err)
		}
		content, err := os.ReadFile(tmpPath)
		if err != nil {
			return util.ReportError(err)
		}
		if len(content) == 0 {
			return util.ReportWarn("Message is empty")
		}
		return openEditorMsg{
			Text: strings.TrimSpace(string(content)),
		}
	})
}

// setEditorPrompt configures the textarea prompt function based on whether
// yolo mode is enabled.
func (m *UI) setEditorPrompt() {
	m.textarea.SetPromptFunc(4, m.editorPromptFunc)
}

// editorPromptFunc returns the appropriate editor prompt style based on
// the current mode (yolo, slash command, or normal).
func (m *UI) editorPromptFunc(info textarea.PromptInfo) string {
	t := m.com.Styles
	if info.LineNumber == 0 {
		if m.com.Workspace.PermissionSkipRequests() {
			if info.Focused {
				return t.Editor.PromptYoloIconFocused.Render()
			}
			return t.Editor.PromptYoloIconBlurred.Render()
		}
		if m.slashMode {
			if info.Focused {
				return t.Editor.PromptSlashIconFocused.Render()
			}
			return t.Editor.PromptSlashIconBlurred.Render()
		}
		if info.Focused {
			return "  > "
		}
		return "::: "
	}

	// Continuation lines
	if m.com.Workspace.PermissionSkipRequests() {
		if info.Focused {
			return t.Editor.PromptYoloDotsFocused.Render()
		}
		return t.Editor.PromptYoloDotsBlurred.Render()
	}
	if m.slashMode {
		if info.Focused {
			return t.Editor.PromptSlashDotsFocused.Render()
		}
		return t.Editor.PromptSlashDotsBlurred.Render()
	}
	if info.Focused {
		return t.Editor.PromptNormalFocused.Render()
	}
	return t.Editor.PromptNormalBlurred.Render()
}

// closeCompletions closes the completions popup and resets state.
func (m *UI) closeCompletions() {
	m.completionsOpen = false
	m.completionsQuery = ""
	m.completionsStartIndex = 0
	if m.completions != nil {
		m.completions.Close()
	}
}

// insertCompletionText replaces the @query in the textarea with the given text.
// Returns false if the replacement cannot be performed.
func (m *UI) insertCompletionText(text string) bool {
	value := m.textarea.Value()
	if m.completionsStartIndex > len(value) {
		return false
	}

	word := m.textareaWord()
	endIdx := min(m.completionsStartIndex+len(word), len(value))
	newValue := value[:m.completionsStartIndex] + text + value[endIdx:]
	m.textarea.SetValue(newValue)
	m.textarea.MoveToEnd()
	m.textarea.InsertRune(' ')
	return true
}

// handleCompletionSelection dispatches a completion selection emitted by the
// completions component. It inserts the accepted value, adds it as context
// where appropriate, and closes the popup unless the selection requested to
// stay open. Any resulting commands are returned.
func (m *UI) handleCompletionSelection(msg tea.Msg) []tea.Cmd {
	var cmds []tea.Cmd
	switch msg := msg.(type) {
	case completions.SelectionMsg[completions.FileCompletionValue]:
		cmds = append(cmds, m.insertFileCompletion(msg.Value.Path))
		if !msg.KeepOpen {
			m.closeCompletions()
		}
	case completions.SelectionMsg[completions.ResourceCompletionValue]:
		cmds = append(cmds, m.insertMCPResourceCompletion(msg.Value))
		if !msg.KeepOpen {
			m.closeCompletions()
		}
	case completions.SelectionMsg[completions.SlashCommandValue]:
		cmds = append(cmds, m.insertSlashCommandCompletion(msg.Value.Name))
		if !msg.KeepOpen {
			m.closeCompletions()
		}
	case completions.ClosedMsg:
		m.completionsOpen = false
	}
	return cmds
}

// insertSlashCommandCompletion inserts the selected slash command into the textarea,
// preserving the / prefix so the user stays in slash command mode.
func (m *UI) insertSlashCommandCompletion(name string) tea.Cmd {
	prevHeight := m.textarea.Height()
	m.textarea.SetValue("/" + name)
	m.textarea.MoveToEnd()
	m.slashMode = true
	return m.handleTextareaHeightChange(prevHeight)
}

// insertFileCompletion inserts the selected file path into the textarea,
// replacing the @query, and adds the file as an attachment.
func (m *UI) insertFileCompletion(path string) tea.Cmd {
	prevHeight := m.textarea.Height()
	if !m.insertCompletionText(path) {
		return nil
	}
	heightCmd := m.handleTextareaHeightChange(prevHeight)

	fileCmd := func() tea.Msg {
		absPath, _ := filepath.Abs(path)

		if m.hasSession() {
			// Skip attachment if file was already read and hasn't been modified.
			lastRead := m.com.Workspace.FileTrackerLastReadTime(context.Background(), m.session.ID, absPath)
			if !lastRead.IsZero() {
				if info, err := os.Stat(path); err == nil && !info.ModTime().After(lastRead) {
					return nil
				}
			}
		} else if slices.Contains(m.sessionFileReads, absPath) {
			return nil
		}

		m.sessionFileReads = append(m.sessionFileReads, absPath)

		// Add file as attachment.
		content, err := os.ReadFile(path)
		if err != nil {
			// If it fails, let the LLM handle it later.
			return nil
		}

		return message.Attachment{
			FilePath: path,
			FileName: filepath.Base(path),
			MimeType: mimeOf(content),
			Content:  content,
		}
	}
	return tea.Batch(heightCmd, fileCmd)
}

// insertMCPResourceCompletion inserts the selected resource into the textarea,
// replacing the @query, and adds the resource as an attachment.
func (m *UI) insertMCPResourceCompletion(item completions.ResourceCompletionValue) tea.Cmd {
	displayText := cmp.Or(item.Title, item.URI)

	prevHeight := m.textarea.Height()
	if !m.insertCompletionText(displayText) {
		return nil
	}
	heightCmd := m.handleTextareaHeightChange(prevHeight)

	resourceCmd := func() tea.Msg {
		contents, err := m.com.Workspace.ReadMCPResource(
			context.Background(),
			item.MCPName,
			item.URI,
		)
		if err != nil {
			slog.Warn("Failed to read MCP resource", "uri", item.URI, "error", err)
			return nil
		}
		if len(contents) == 0 {
			return nil
		}

		content := contents[0]
		var data []byte
		if content.Text != "" {
			data = []byte(content.Text)
		} else if len(content.Blob) > 0 {
			data = content.Blob
		}
		if len(data) == 0 {
			return nil
		}

		mimeType := item.MIMEType
		if mimeType == "" && content.MIMEType != "" {
			mimeType = content.MIMEType
		}
		if mimeType == "" {
			mimeType = "text/plain"
		}

		return message.Attachment{
			FilePath: item.URI,
			FileName: displayText,
			MimeType: mimeType,
			Content:  data,
		}
	}
	return tea.Batch(heightCmd, resourceCmd)
}

// completionsPosition returns the X and Y position for the completions popup.
func (m *UI) completionsPosition() image.Point {
	cur := m.textarea.Cursor()
	if cur == nil {
		return image.Point{
			X: m.layout.editor.Min.X,
			Y: m.layout.editor.Min.Y,
		}
	}
	return image.Point{
		X: cur.X + m.layout.editor.Min.X,
		Y: m.layout.editor.Min.Y + cur.Y,
	}
}

// textareaWord returns the current word at the cursor position.
func (m *UI) textareaWord() string {
	return m.textarea.Word()
}

// isWhitespace returns true if the byte is a whitespace character.
func isWhitespace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

// isAgentBusy returns true if the agent coordinator exists and is currently
// busy processing a request.
func (m *UI) isAgentBusy() bool {
	return m.com.Workspace.AgentIsReady() &&
		m.com.Workspace.AgentIsBusy()
}

// hasSession returns true if there is an active session with a valid ID.
func (m *UI) hasSession() bool {
	return m.session != nil && m.session.ID != ""
}

// mimeOf detects the MIME type of the given content.
func mimeOf(content []byte) string {
	mimeBufferSize := min(512, len(content))
	return http.DetectContentType(content[:mimeBufferSize])
}

var readyPlaceholders = [...]string{
	"Ready!",
	"Ready...",
	"Ready?",
	"Ready for instructions",
}

var workingPlaceholders = [...]string{
	"Working!",
	"Working...",
	"Brrrrr...",
	"Prrrrrrrr...",
	"Processing...",
	"Thinking...",
}

// randomizePlaceholders selects random placeholder text for the textarea's
// ready and working states.
func (m *UI) randomizePlaceholders() {
	m.workingPlaceholder = workingPlaceholders[rand.Intn(len(workingPlaceholders))]
	m.readyPlaceholder = readyPlaceholders[rand.Intn(len(readyPlaceholders))]
}

// renderEditorView renders the editor view with attachments if any.
func (m *UI) renderEditorView(width int) string {
	var attachmentsView string
	if len(m.attachments.List()) > 0 {
		attachmentsView = m.attachments.Render(width)
	}
	return strings.Join([]string{
		attachmentsView,
		m.textarea.View(),
		"", // margin at bottom of editor
	}, "\n")
}

// cacheSidebarLogo renders and caches the sidebar logo at the specified width.
func (m *UI) cacheSidebarLogo(width int) {
	m.sidebarLogo = renderLogo(m.com.Styles, m.com.Styles.LogoConfig.AppTitle, m.com.Styles.LogoConfig.FigletFont, m.com.Styles.LogoConfig.FigletSolid, true, false, width)
}

// applyTheme replaces the active styles with the given theme, drops the
// shared markdown renderer cache, and refreshes every component that
// caches style data.
func (m *UI) applyTheme(s styles.Styles) {
	*m.com.Styles = s
	common.InvalidateMarkdownRendererCache()
	m.refreshStyles()
}

// refreshStyles pushes the current *m.com.Styles into every subcomponent
// that copies or pre-renders style-dependent values at construction time.
func (m *UI) refreshStyles() {
	t := m.com.Styles
	m.header.refresh()
	if m.layout.sidebar.Dx() > 0 {
		m.cacheSidebarLogo(m.layout.sidebar.Dx())
	}
	// The logo block is style-dependent, so drop its cache with the theme.
	m.sidebarSmallLogoKey = ""
	m.textarea.SetStyles(t.Editor.Textarea)
	m.completions.SetStyles(t.Completions.Normal, t.Completions.Focused, t.Completions.Match)
	m.attachments.Renderer().SetStyles(
		t.Attachments.Normal,
		t.Attachments.Deleting,
		t.Attachments.Image,
		t.Attachments.Text,
		t.Attachments.Skill,
	)
	m.todoSpinner.Style = t.Pills.TodoSpinner
	m.status.help.Styles = t.Help
	m.chat.InvalidateRenderCaches()
}

// attachSkill reads a skill's content by ID and returns it as a markdown
// attachment to be added to the attachment toolbar. The user can then
// compose a message and send it with the skill attached.
// The name parameter is used as a fallback when the server does not
// return one.
func (m *UI) attachSkill(skillID, name string) tea.Cmd {
	return func() tea.Msg {
		content, result, err := m.com.Workspace.ReadSkill(context.Background(), skillID)
		if err != nil {
			return util.NewErrorMsg(err)
		}
		fileName := result.Name
		if fileName == "" {
			fileName = name
		}
		return message.Attachment{
			FilePath: fileName,
			FileName: fileName,
			MimeType: "text/markdown",
			Content:  content,
		}
	}
}

// sendMessage sends a message with the given content and attachments.
func (m *UI) sendMessage(content string, attachments ...message.Attachment) tea.Cmd {
	trimmed := strings.TrimSpace(content)
	if strings.HasPrefix(trimmed, "/") {
		slog.Warn("sendMessage: blocked sending slash command to agent", "content", content)
		if cmd := m.handleSlashCommand(trimmed); cmd != nil {
			return cmd
		}
		return func() tea.Msg { return nil }
	}

	if !m.com.Workspace.AgentIsReady() {
		return util.ReportError(fmt.Errorf("coder agent is not initialized"))
	}

	var cmds []tea.Cmd
	if !m.hasSession() {
		newSession, err := m.com.Workspace.CreateSession(context.Background(), "New Session")
		if err != nil {
			return util.ReportError(err)
		}
		if m.forceCompactMode {
			m.isCompact = true
		}
		if newSession.ID != "" {
			m.session = &newSession
			cmds = append(cmds, m.loadSession(newSession.ID))
		}
		m.setState(uiChat, m.focus)
	}

	ctx := context.Background()
	cmds = append(cmds, func() tea.Msg {
		for _, path := range m.sessionFileReads {
			m.com.Workspace.FileTrackerRecordRead(ctx, m.session.ID, path)
			m.com.Workspace.LSPStart(ctx, path)
		}
		return nil
	})

	// Capture session ID to avoid race with main goroutine updating m.session.
	sessionID := m.session.ID
	slog.Info("sendMessage: calling AgentRun",
		"session_id", sessionID,
		"content_len", len(content),
		"attachment_count", len(attachments),
	)
	for i, att := range attachments {
		slog.Info("sendMessage: attachment details",
			"index", i,
			"file_name", att.FileName,
			"file_path", att.FilePath,
			"content_len", len(att.Content),
		)
	}
	cmds = append(cmds, func() tea.Msg {
		// AgentRun is fire-and-forget: it returns once the prompt has
		// been accepted (HTTP 202) or synchronously with a validation
		// or transport error. Run failures and cancellation surface
		// through SSE-derived events, not this return value.
		err := m.com.Workspace.AgentRun(context.Background(), sessionID, content, attachments...)
		if err != nil {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  fmt.Sprintf("%v", err),
			}
		}
		return nil
	})
	return tea.Batch(cmds...)
}

const cancelTimerDuration = 2 * time.Second

const goalTimerTickDuration = 1 * time.Second

// goalTimerTickCmd creates a command that ticks the goal elapsed time display.
func goalTimerTickCmd() tea.Cmd {
	return tea.Tick(goalTimerTickDuration, func(time.Time) tea.Msg {
		return goalTimerTickMsg{}
	})
}

// cancelTimerCmd creates a command that expires the cancel timer.
func cancelTimerCmd() tea.Cmd {
	return tea.Tick(cancelTimerDuration, func(time.Time) tea.Msg {
		return cancelTimerExpiredMsg{}
	})
}

// cancelAgent handles the cancel key press. The first press sets isCanceling to true
// and starts a timer. The second press (before the timer expires) actually
// cancels the agent.

// registerSlashCommands sets up the mapping between slash command names and their TUI handlers.
func (m *UI) registerSlashCommands() {
	m.slashHandlers = map[string]slashCommandHandler{
		"goal":    m.handleGoalSlashCommand,
		"name":    m.handleNameSlashCommand,
		"compact": m.handleCompactSlashCommand,
		"memory":  m.handleMemorySlashCommand,
		"pin":     m.handlePinSlashCommand,
		"stats":   m.handleStatsSlashCommand,
		"learn":   m.handleLearnSlashCommand,
		"quit":    m.handleQuitSlashCommand,
		"update":  m.handleUpdateSlashCommand,
	}
	m.slashHandlers["pin"] = m.handlePinSlashCommand
	if agent.StructuralSearchAvailable {
		m.slashHandlers["languages"] = m.handleLanguagesSlashCommand
	}
}

// handleGoalSlashCommand handles the "/goal" slash command.
func (m *UI) handleGoalSlashCommand(args []string) tea.Cmd {
	if len(args) == 0 {
		// Just /goal, show status.
		if !m.hasSession() {
			return util.ReportWarn("Start a session first to see goal status.")
		}
		return func() tea.Msg {
			g, err := m.com.Workspace.GoalGet(context.Background(), m.session.ID)
			if err != nil {
				return util.ReportError(err)()
			}
			if g == nil {
				return util.NewInfoMsg("No active goal for this session.")
			}
			return util.NewInfoMsg(fmt.Sprintf("Goal: %s", g.Objective))
		}
	}

	subcommand := args[0]
	switch subcommand {
	case "clear":
		if !m.hasSession() {
			return util.ReportWarn("Start a session first.")
		}
		return func() tea.Msg {
			m.com.Workspace.GoalClear(context.Background(), m.session.ID)
			return nil
		}
	case "resume":
		if !m.hasSession() {
			return util.ReportWarn("Start a session first.")
		}
		return func() tea.Msg {
			g, err := m.com.Workspace.GoalResume(context.Background(), m.session.ID)
			if err != nil {
				return util.ReportError(err)()
			}
			if g == nil {
				return util.NewInfoMsg("No active goal to resume.")
			}
			// Same event the Commands-menu resume publishes, so the goal
			// pill and sidebar panel refresh from the resumed status.
			return pubsub.Event[goal.Goal]{
				Type:    pubsub.UpdatedEvent,
				Payload: *g,
			}
		}
	default:
		if !m.hasSession() {
			return util.ReportWarn("Start a session first.")
		}
		objective := strings.Join(args, " ")
		return func() tea.Msg {
			m.com.Workspace.GoalSet(context.Background(), m.session.ID, objective)
			return nil
		}
	}
}

// handleNameSlashCommand handles the "/name" slash command.
func (m *UI) handleNameSlashCommand(args []string) tea.Cmd {
	if !m.hasSession() {
		return util.ReportWarn("Start a session first.")
	}
	if len(args) == 0 {
		return func() tea.Msg {
			if err := m.com.Workspace.AgentGenerateTitle(context.Background(), m.session.ID); err != nil {
				return util.ReportError(err)()
			}
			return util.NewInfoMsg("Generating session title...")
		}
	}

	title := strings.Join(args, " ")
	title = strings.TrimSpace(title)
	if title == "" {
		return util.ReportWarn("Please provide a session name.")
	}

	return func() tea.Msg {
		if err := m.com.Workspace.RenameSession(context.Background(), m.session.ID, title); err != nil {
			return util.ReportError(err)()
		}
		return util.NewInfoMsg(fmt.Sprintf("Session renamed to %q", title))
	}
}

// handleCompactSlashCommand handles the "/compact" slash command to trigger on-demand session summarization.
func (m *UI) handleCompactSlashCommand(args []string) tea.Cmd {
	if !m.hasSession() {
		return util.ReportWarn("Start a session first.")
	}
	if m.isAgentBusy() {
		return util.ReportWarn("Agent is busy, please wait before compacting session...")
	}
	return func() tea.Msg {
		if err := m.com.Workspace.AgentSummarize(context.Background(), m.session.ID); err != nil {
			return util.ReportError(err)()
		}
		return util.NewInfoMsg("Session compaction started")
	}
}

// handleMenuSlashCommand handles the "/menu" slash command.
func (m *UI) handleMenuSlashCommand(args []string) tea.Cmd {
	return m.openCommandsDialog()
}

// handleStatsSlashCommand handles the "/stats" slash command.
func (m *UI) handleStatsSlashCommand(args []string) tea.Cmd {
	return m.openUsageStatsDialog()
}

// handleQuitSlashCommand handles the "/quit" slash command.
func (m *UI) handleQuitSlashCommand(args []string) tea.Cmd {
	if m.dialog.ContainsDialog(dialog.QuitID) {
		m.dialog.BringToFront(dialog.QuitID)
	} else {
		m.dialog.OpenDialog(dialog.NewQuit(m.com))
	}
	return func() tea.Msg { return nil }
}

// handleUpdateSlashCommand handles the "/update" slash command. It runs the
// same auto update flow as the "Check for Updates" command-menu item: check
// for the latest release, then rebuild (dev builds) or download (release
// builds) and swap the binary in the background.
func (m *UI) handleUpdateSlashCommand(args []string) tea.Cmd {
	return func() tea.Msg {
		result, err := update.Run(context.Background(), version.Version, update.RunOptions{
			Mode: update.ModeAuto,
		})
		if err != nil {
			return util.NewErrorMsg(err)
		}
		return util.NewInfoMsg(result.Detail)
	}
}

// handlePinSlashCommand handles the "/pin" slash command.
// Toggles the pinned state of the current session.
func (m *UI) handlePinSlashCommand(args []string) tea.Cmd {
	if !m.hasSession() {
		return util.ReportWarn("Start a session first.")
	}
	if m.session.IsPinned {
		return func() tea.Msg {
			if err := m.com.Workspace.UnpinSession(context.Background(), m.session.ID); err != nil {
				return util.ReportError(err)
			}
			m.session.IsPinned = false
			return util.ReportInfo("Session unpinned.")
		}
	}
	return func() tea.Msg {
		if err := m.com.Workspace.PinSession(context.Background(), m.session.ID); err != nil {
			return util.ReportError(err)
		}
		m.session.IsPinned = true
		return util.ReportInfo("Session pinned.")
	}
}

// handleLanguagesSlashCommand handles the "/languages" slash command.
func (m *UI) handleLanguagesSlashCommand(args []string) tea.Cmd {
	if cmd := m.openLanguagesDialog(); cmd != nil {
		return cmd
	}
	return func() tea.Msg { return nil }
}

// handleLearnSlashCommand handles the "/learn" slash command.
func (m *UI) handleLearnSlashCommand(args []string) tea.Cmd {
	if len(args) == 0 {
		return util.ReportWarn("Please provide a URL, directory path, or description. Example: /learn https://example.com/docs")
	}

	source := strings.Join(args, " ")

	// Compose the structured prompt that guides the agent.
	prompt := fmt.Sprintf(
		"I want you to learn a new skill and author a reusable SKILL.md file for it based on this source: %q.\n\n"+
			"Please follow these instructions:\n"+
			"1. Use your tools (e.g., reading directories, viewing files, or extracting web content) to gather all necessary information.\n"+
			"2. Design a high-quality, reusable SKILL.md following the standard Phosphor and ecosystem skill guidelines.\n"+
			"The skill file MUST adhere strictly to this template structure:\n\n"+
			"```markdown\n"+
			"---\n"+
			"name: [kebab-case-folder-name-here]\n"+
			"description: [Concise one-liner <= 60 chars: Use when X occurs to achieve Y]\n"+
			"category: [coding | testing | operations | design]\n"+
			"version: 1.0.0\n"+
			"author: Phosphor Agent\n"+
			"---\n\n"+
			"## When to use\n"+
			"[Describe the specific symptoms, triggers, or user intents that should trigger this skill. E.g., \"Use this skill when the user asks for assistance with database schema migrations or troubleshooting SQL connection pools.\"]\n\n"+
			"## Step-by-step procedures\n"+
			"1. [Step 1]\n"+
			"2. [Step 2]\n"+
			"3. [Step 3]\n\n"+
			"## Examples\n"+
			"* **Prompt:** \"[Example prompt triggering this skill]\"\n"+
			"* **Expected Result:** [What the agent should produce/do]\n\n"+
			"## Reference Assets\n"+
			"[List any local scripts, templates, or files the agent should view or execute to perform this skill. If none exist, specify \"None.\"]\n"+
			"```\n\n"+
			"3. Write the completed skill file to `.agents/skills/<name>/SKILL.md` using your file-writing tool.\n"+
			"4. Confirm in chat when the skill has been successfully authored and saved.",
		source,
	)

	// Submit this prompt to the agent as a normal turn.
	return m.sendMessage(prompt)
}

// handleSlashCommand processes slash commands from the textarea.
// isCompleteSlashCommand reports whether value is a fully typed slash command
// that takes no arguments and has a registered handler. Such commands can run
// immediately on Enter instead of first being accepted from the completion
// popup, so the user does not have to press Enter a second time.
func (m *UI) isCompleteSlashCommand(value string) bool {
	if !strings.HasPrefix(value, "/") {
		return false
	}
	parts := strings.Fields(value)
	if len(parts) != 1 {
		return false
	}
	cmdName := strings.TrimLeft(parts[0], "/")
	if cmdName == "" {
		return false
	}
	if _, ok := m.slashHandlers[cmdName]; !ok {
		return false
	}
	for _, cmd := range commands.GetSlashCommands() {
		if cmd.Name == cmdName {
			return len(cmd.Arguments) == 0
		}
	}
	return false
}

// isRunnableSlashCommand reports whether value is a slash command the user has
// finished typing to the point that Enter should run it now rather than be
// routed into the completion popup. Two shapes qualify: an argument-free command
// typed in full (for example '/compact'), and a command that takes arguments
// with at least one argument token already present (for example
// '/memory review'). Both resolve to a registered handler, so running them is
// safe; anything else, including a half-typed name still being completed, is not.
func (m *UI) isRunnableSlashCommand(value string) bool {
	if !strings.HasPrefix(value, "/") {
		return false
	}
	parts := strings.Fields(value)
	if len(parts) == 0 {
		return false
	}
	cmdName := strings.TrimLeft(parts[0], "/")
	if cmdName == "" {
		return false
	}
	if _, ok := m.slashHandlers[cmdName]; !ok {
		return false
	}
	// More than one field means the user typed past the command name into its
	// arguments, so the command is as finished as it is going to be.
	if len(parts) >= 2 {
		return true
	}
	for _, cmd := range commands.GetSlashCommands() {
		if cmd.Name == cmdName {
			return len(cmd.Arguments) == 0
		}
	}
	return false
}

func (m *UI) handleSlashCommand(value string) tea.Cmd {
	// Check if the value starts with a slash.
	if !strings.HasPrefix(value, "/") {
		return nil
	}

	m.slashMode = false
	m.closeCompletions()
	if m.textarea.Value() != "" {
		m.textarea.SetValue("")
	}

	// Extract command name and arguments.
	parts := strings.Fields(value)
	cmdName := parts[0][1:] // Remove leading "/"

	if handler, ok := m.slashHandlers[cmdName]; ok {
		return handler(parts[1:])
	}

	// Check if it's a registered slash command but not yet implemented.
	for _, cmd := range commands.GetSlashCommands() {
		if cmd.Name == cmdName {
			return util.ReportWarn(fmt.Sprintf("Slash command /%s not yet implemented.", cmdName))
		}
	}
	// Block unrecognized slash commands from being sent as messages.
	return util.ReportWarn(fmt.Sprintf("Unrecognized slash command: /%s. Use the command palette for available commands.", cmdName))
}

func (m *UI) cancelAgent() tea.Cmd {
	if !m.hasSession() {
		return nil
	}

	if m.isCanceling {
		// Second escape press - actually cancel the agent.
		m.isCanceling = false
		// Always attempt cancel even if agent appears ready — it may be
		// stuck in a loop and not reporting correctly.
		if m.com.Workspace.AgentIsReady() {
			m.com.Workspace.AgentCancel(m.session.ID)
		}
		// Cancel clears any queued prompts, so they will never echo into
		// the chat; drop the send gate or Enter stays dead until restart.
		m.userMessageAwaited = false
		// Stop the spinning todo indicator.
		m.todoIsSpinning = false
		m.renderPills()
		return nil
	}

	// Check if there are queued prompts - if so, clear the queue. The
	// queued prompts will never echo into the chat, so drop the send gate
	// as well or Enter stays dead until restart.
	if m.com.Workspace.AgentQueuedPrompts(m.session.ID) > 0 {
		m.com.Workspace.AgentClearQueue(m.session.ID)
		m.userMessageAwaited = false
		return nil
	}

	// First escape press - set canceling state and start timer.
	m.isCanceling = true
	return cancelTimerCmd()
}

// openDialog opens a dialog by its ID.
func (m *UI) openDialog(id string) tea.Cmd {
	var cmds []tea.Cmd
	switch id {
	case dialog.SessionsID:
		if cmd := m.openSessionsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.CronSessionsID:
		if cmd := m.openCronSessionsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.CronJobsID:
		if cmd := m.openCronJobsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.SkillsID:
		if cmd := m.openSkillsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ModelsID:
		if cmd := m.openModelsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.CommandsID:
		if cmd := m.openCommandsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ModelSettingsID:
		if cmd := m.openModelSettingsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.NotificationsID:
		if cmd := m.openNotificationsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.PreferencesID:
		if cmd := m.openPreferencesDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ThemesID:
		if m.dialog.ContainsDialog(dialog.ThemesID) {
			m.dialog.BringToFront(dialog.ThemesID)
			break
		}
		m.dialog.OpenDialog(dialog.NewThemes(m.com))
	case dialog.FilePickerID:
		if cmd := m.openFilesDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.QuitID:
		if cmd := m.openQuitDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.UsageID:
		if cmd := m.openUsageStatsDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.PruneDaysID:
		if cmd := m.openPruneDaysDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.WorkspaceIndexID:
		if cmd := m.openWorkspaceIndexDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ProviderWizardID:
		if cmd := m.openProviderWizardDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.ProviderManagerID:
		if cmd := m.openProviderManagerDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	case dialog.MCPManagementID:
		if cmd := m.openMCPManagementDialog(); cmd != nil {
			cmds = append(cmds, cmd)
		}
	default:
		// Unknown dialog
		break
	}
	return tea.Batch(cmds...)
}

// openQuitDialog opens the quit confirmation dialog.
func (m *UI) openQuitDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.QuitID) {
		// Bring to front
		m.dialog.BringToFront(dialog.QuitID)
		return nil
	}

	quitDialog := dialog.NewQuit(m.com)
	m.dialog.OpenDialog(quitDialog)
	return nil
}

// openPreviewDialog opens the attachment preview dialog.
func (m *UI) openPreviewDialog(attach message.Attachment) tea.Cmd {
	if m.dialog.ContainsDialog(dialog.PreviewID) {
		m.dialog.CloseDialog(dialog.PreviewID)
	}
	// Filter to only paste attachments for navigation.
	var pasteAttachments []message.Attachment
	for _, at := range m.attachments.List() {
		if strings.HasPrefix(at.FileName, "paste_") && strings.HasSuffix(at.FileName, ".txt") {
			pasteAttachments = append(pasteAttachments, at)
		}
	}
	previewDialog := dialog.NewPreview(m.com, attach, pasteAttachments)
	m.dialog.OpenDialog(previewDialog)
	return nil
}

// openModelsDialog opens the models dialog.
func (m *UI) openModelsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.ModelsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.ModelsID)
		return nil
	}

	isOnboarding := m.state == uiOnboarding
	modelsDialog, err := dialog.NewModels(m.com, isOnboarding)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(modelsDialog)

	return nil
}

// openProviderWizardDialog opens the custom provider setup wizard.
func (m *UI) openProviderWizardDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.ProviderWizardID) {
		// Bring to front
		m.dialog.BringToFront(dialog.ProviderWizardID)
		return nil
	}

	m.dialog.OpenDialog(dialog.NewProviderWizard(m.com))

	return nil
}

// setupProvider persists a wizard-collected custom provider to the global
// config. Each write auto-reloads the store, so the provider is available
// in the switch-model dialog as soon as the last field lands.
func (m *UI) setupProvider(msg dialog.ActionSetupProvider) tea.Cmd {
	ws := m.com.Workspace
	if ws == nil {
		return util.ReportError(fmt.Errorf("no workspace available to save the provider"))
	}

	models := make([]map[string]any, 0, len(msg.Models))
	for _, id := range msg.Models {
		model := map[string]any{"id": id, "name": id}
		if msg.ContextW > 0 {
			model["context_window"] = msg.ContextW
		}
		if msg.Attachments != nil {
			model["supports_attachments"] = *msg.Attachments
		}
		models = append(models, model)
	}

	type configField struct {
		key   string
		value any
	}
	fields := []configField{
		{fmt.Sprintf("providers.%s.name", msg.ProviderID), msg.ProviderID},
		{fmt.Sprintf("providers.%s.type", msg.ProviderID), "openai-compat"},
		{fmt.Sprintf("providers.%s.base_url", msg.ProviderID), msg.BaseURL},
		{fmt.Sprintf("providers.%s.models", msg.ProviderID), models},
	}
	if msg.APIKey != "" {
		fields = append(fields, configField{
			fmt.Sprintf("providers.%s.api_key", msg.ProviderID), msg.APIKey,
		})
	}

	for _, f := range fields {
		if err := ws.SetConfigField(config.ScopeGlobal, f.key, f.value); err != nil {
			return util.ReportError(fmt.Errorf("failed to save provider %q: %w", msg.ProviderID, err))
		}
	}

	m.dialog.CloseDialog(dialog.ProviderWizardID)
	if m.state == uiOnboarding {
		// handleSelectModel bails out (and closes nothing) when the
		// agent is busy — another client can start the shared agent
		// during onboarding in client/server mode. Check before closing
		// the wizard and picker so the user can retry after the agent
		// finishes instead of landing in a dialog-less dead end. The
		// OAuth carve-out mirrors handleSelectModel.
		if m.isAgentBusy() && !m.dialog.ContainsDialog(dialog.OAuthID) {
			m.dialog.CloseDialog(dialog.ProviderWizardID)
			return util.ReportWarn("Agent is busy, please wait...")
		}
		// The user just added this provider to set up their endpoint;
		// pick its first model directly so onboarding completes instead
		// of bouncing back to the provider list. This mirrors the
		// API-key dialog, which selects the model the user was on. The
		// small model defaults to the same one via GetDefaultSmallModel.
		// handleSelectModel is called directly rather than emitted as an
		// action: by the time an action would round-trip through
		// handleDialogMsg, setupProvider has already flipped the state
		// to landing and the onboarding branch would no longer run.
		if len(msg.Models) > 0 {
			m.dialog.CloseDialog(dialog.ModelsID)
			if cmd := m.handleSelectModel(dialog.ActionSelectModel{
				Provider: catwalk.Provider{
					ID:   catwalk.InferenceProvider(msg.ProviderID),
					Name: msg.ProviderID,
				},
				Model: config.SelectedModel{
					Provider: msg.ProviderID,
					Model:    msg.Models[0],
				},
				ModelType: config.SelectedModelTypeLarge,
			}); cmd != nil {
				return cmd
			}
			return util.ReportInfo(fmt.Sprintf(
				"Provider %q added. %s is ready — Ctrl+L to switch models.",
				msg.ProviderID, msg.Models[0],
			))
		}
		// No models collected (older/invalid flow): refresh the list so
		// the provider appears for manual selection.
		m.dialog.CloseDialog(dialog.ModelsID)
		if cmd := m.openModelsDialog(); cmd != nil {
			return cmd
		}
		return util.ReportInfo(fmt.Sprintf(
			"Provider %q added. Pick one of its models to continue.",
			msg.ProviderID,
		))
	}
	return util.ReportInfo(fmt.Sprintf(
		"Provider %q (%s) added to the global config. Press Ctrl+L to switch models.",
		msg.ProviderID, msg.BaseURL,
	))
}

// openProviderManagerDialog opens the custom provider management dialog.
func (m *UI) openProviderManagerDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.ProviderManagerID) {
		// Bring to front
		m.dialog.BringToFront(dialog.ProviderManagerID)
		return nil
	}

	m.dialog.OpenDialog(dialog.NewProviderManager(m.com))

	return nil
}

// deleteCustomProvider removes a custom provider from every config file
// the app can write. If the entry also lives in the hand-edited global
// config file (which the app never writes), the user is told to remove it
// there as well.
func (m *UI) deleteCustomProvider(msg dialog.ActionDeleteProvider) tea.Cmd {
	ws := m.com.Workspace
	if ws == nil {
		return util.ReportError(fmt.Errorf("no workspace available to remove the provider"))
	}

	key := "providers." + msg.ProviderID
	if err := ws.RemoveConfigField(config.ScopeGlobal, key); err != nil {
		return util.ReportError(fmt.Errorf("failed to remove provider %q: %w", msg.ProviderID, err))
	}
	if msg.Scope == config.ScopeWorkspace {
		if err := ws.RemoveConfigField(config.ScopeWorkspace, key); err != nil {
			return util.ReportError(fmt.Errorf("failed to remove provider %q: %w", msg.ProviderID, err))
		}
	}

	if slices.Contains(msg.Sources, config.GlobalConfig()) {
		return util.ReportWarn(fmt.Sprintf(
			"Provider %q removed from the app config, but it is still defined in %s - remove it there to delete it completely.",
			msg.ProviderID, config.GlobalConfig(),
		))
	}
	return util.ReportInfo(fmt.Sprintf("Provider %q removed.", msg.ProviderID))
}

// updateProviderField writes a single provider-level field collected by
// the provider manager. A nil Value removes the field.
func (m *UI) updateProviderField(msg dialog.ActionUpdateProviderField) tea.Cmd {
	ws := m.com.Workspace
	if ws == nil {
		return util.ReportError(fmt.Errorf("no workspace available to save the provider"))
	}

	key := fmt.Sprintf("providers.%s.%s", msg.ProviderID, msg.Key)
	var err error
	if msg.Value == nil {
		err = ws.RemoveConfigField(msg.Scope, key)
	} else {
		err = ws.SetConfigField(msg.Scope, key, msg.Value)
	}
	if err != nil {
		return util.ReportError(fmt.Errorf("failed to update provider %q: %w", msg.ProviderID, err))
	}
	return nil
}

// updateProviderModels replaces the whole models array of a provider. The
// manager preserves unknown keys, so this round-trips user-authored model
// entries without loss.
func (m *UI) updateProviderModels(msg dialog.ActionUpdateProviderModels) tea.Cmd {
	ws := m.com.Workspace
	if ws == nil {
		return util.ReportError(fmt.Errorf("no workspace available to save the models"))
	}

	key := fmt.Sprintf("providers.%s.models", msg.ProviderID)
	if err := ws.SetConfigField(msg.Scope, key, msg.Models); err != nil {
		return util.ReportError(fmt.Errorf("failed to update models for provider %q: %w", msg.ProviderID, err))
	}
	return nil
}

// openCommandsDialog opens the commands dialog.
func (m *UI) openCommandsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.CommandsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.CommandsID)
		return nil
	}

	var sessionID string
	hasSession := m.session != nil
	if hasSession {
		sessionID = m.session.ID
	}
	hasTodos := hasSession && hasIncompleteTodos(m.session.Todos)
	hasQueue := m.promptQueue > 0

	var goalStatus goal.GoalStatus
	if m.currentGoal != nil {
		goalStatus = m.currentGoal.Status
	}

	// Offer the Memory tab whenever the subsystem is reachable. Prefer the live
	// store the commands themselves use: if it resolved, the tab is unambiguously
	// useful. Otherwise fall back to config, and when config is unavailable (a nil
	// or remote workspace) default to the shipped on-by-efault, because a nil config
	// is not the same thing as an opted-out memory and silently hiding the
	// diagnostic menu on it is precisely how the section becomes unreachable.
	hasMemory := m.memoryStore() != nil
	if !hasMemory {
		if cfg := m.com.Config(); cfg != nil {
			hasMemory = cfg.Memory.EnabledOrAuto()
		} else {
			hasMemory = true
		}
	}

	commands, err := dialog.NewCommands(m.com, sessionID, hasSession, hasTodos, hasQueue, hasMemory, goalStatus, m.customCommands, m.mcpPrompts)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(commands)

	return commands.InitialCmd()
}

// openModelSettingsDialog opens the model settings dialog.
func (m *UI) openModelSettingsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.ModelSettingsID) {
		m.dialog.BringToFront(dialog.ModelSettingsID)
		return nil
	}

	modelSettingsDialog, err := dialog.NewModelSettings(m.com)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(modelSettingsDialog)
	return nil
}

// openUsageStatsDialog opens the usage stats dialog.
func (m *UI) openUsageStatsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.UsageID) {
		m.dialog.BringToFront(dialog.UsageID)
		return nil
	}

	usageDialog := dialog.NewUsage(m.com)
	m.dialog.OpenDialog(usageDialog)
	return func() tea.Msg {
		return dialog.LoadUsageDataMsg{}
	}
}

// openPruneDaysDialog opens the prune days selection dialog.
func (m *UI) openPruneDaysDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.PruneDaysID) {
		m.dialog.BringToFront(dialog.PruneDaysID)
		return nil
	}

	pruneDialog, err := dialog.NewPruneDays(m.com)
	if err != nil {
		return func() tea.Msg {
			return util.ReportError(err)
		}
	}
	m.dialog.OpenDialog(pruneDialog)
	return nil
}

// openNotificationsDialog opens the notification style picker dialog.
func (m *UI) openLanguagesDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.LanguagesID) {
		m.dialog.BringToFront(dialog.LanguagesID)
		return nil
	}

	languagesDialog := dialog.NewLanguages(m.com)
	m.dialog.OpenDialog(languagesDialog)
	return nil
}

// openNotificationsDialog opens the notification style picker dialog.
func (m *UI) openNotificationsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.NotificationsID) {
		m.dialog.BringToFront(dialog.NotificationsID)
		return nil
	}

	notificationsDialog := dialog.NewNotifications(m.com)
	m.dialog.OpenDialog(notificationsDialog)
	return nil
}

// openPreferencesDialog opens the display preferences dialog.
func (m *UI) openPreferencesDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.PreferencesID) {
		m.dialog.BringToFront(dialog.PreferencesID)
		return nil
	}

	preferencesDialog := dialog.NewPreferences(m.com)
	m.dialog.OpenDialog(preferencesDialog)
	return nil
}

// openWorkspaceIndexDialog opens the FTS5 workspace symbol search dialog.
func (m *UI) openWorkspaceIndexDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.WorkspaceIndexID) {
		m.dialog.BringToFront(dialog.WorkspaceIndexID)
		return nil
	}

	workspaceIndexDialog := dialog.NewWorkspaceIndex(m.com, m.symbolIndex)
	m.dialog.OpenDialog(workspaceIndexDialog)
	return workspaceIndexDialog.InitialCmd()
}

// workspaceFullText returns the FTS5 (workspace search) config block, or nil
// when it has not been configured.
func workspaceFullText(cfg *config.Config) *config.FullTextIndex {
	if cfg == nil || cfg.WorkspaceSearch == nil {
		return nil
	}
	return cfg.WorkspaceSearch.FullText
}

// startWorkspaceIndexBuild runs a full FTS5 index build in the background and
// reports the outcome. It guards against overlapping builds with the same
// cross-process lock the startup build uses, and the store's single-writer
// serialization keeps concurrent inserts safe. The blocking work lives in the
// returned [tea.Cmd] so it stays off the UI thread.
func (m *UI) startWorkspaceIndexBuild() tea.Cmd {
	store := m.symbolIndex
	root := m.com.Workspace.WorkingDir()
	wi := workspaceFullText(m.com.Config())
	var (
		maxSize  int
		conc     int
		yield    int
		excludes []string
	)
	if wi != nil {
		maxSize = wi.MaxFileSize
		conc = wi.MaxConcurrent
		yield = wi.YieldEvery
		excludes = wi.ExcludePatterns
	}
	return func() tea.Msg {
		if store == nil {
			return util.NewWarnMsg("Workspace index is not available")
		}
		lockPath := filepath.Join(root, ".phosphor", "workspace_index.lock")
		release, err := lock.TryFile(lockPath)
		if err != nil {
			return util.NewWarnMsg("A workspace index build is already running")
		}
		defer release()
		indexer := workspaceindex.NewIndexer(store, maxSize)
		indexer.SetLimits(conc, yield)
		indexer.SetIndexDocuments(wi.IndexDocumentsEnabled())
		if err := indexer.IndexWorkspace(context.Background(), root, excludes); err != nil {
			slog.Warn("Workspace index build failed", "error", err)
			return util.NewErrorMsg(err)
		}
		files, _ := store.CountFiles(context.Background())
		symbols, _ := store.CountSymbols(context.Background())
		docs, _ := store.CountDocs(context.Background())
		return util.NewInfoMsg(fmt.Sprintf("Workspace index built: %d files, %d symbols, %d docs", files, symbols, docs))
	}
}

// startWorkspaceIndexRebuild clears the FTS5 index and re-walks the workspace
// from scratch under a single cross-process lock, so no stale rows can survive
// between the clear and the re-index. The blocking work lives in the returned
// [tea.Cmd] so it stays off the UI thread.
func (m *UI) startWorkspaceIndexRebuild() tea.Cmd {
	store := m.symbolIndex
	root := m.com.Workspace.WorkingDir()
	wi := workspaceFullText(m.com.Config())
	var (
		maxSize  int
		conc     int
		yield    int
		excludes []string
	)
	if wi != nil {
		maxSize = wi.MaxFileSize
		conc = wi.MaxConcurrent
		yield = wi.YieldEvery
		excludes = wi.ExcludePatterns
	}
	return func() tea.Msg {
		if store == nil {
			return util.NewWarnMsg("Workspace index is not available")
		}
		lockPath := filepath.Join(root, ".phosphor", "workspace_index.lock")
		release, err := lock.TryFile(lockPath)
		if err != nil {
			return util.NewWarnMsg("A workspace index build is already running")
		}
		defer release()
		ctx := context.Background()
		if err := store.Clear(ctx); err != nil {
			slog.Warn("Workspace index clear failed", "error", err)
			return util.NewErrorMsg(err)
		}
		indexer := workspaceindex.NewIndexer(store, maxSize)
		indexer.SetLimits(conc, yield)
		indexer.SetIndexDocuments(wi.IndexDocumentsEnabled())
		if err := indexer.IndexWorkspace(ctx, root, excludes); err != nil {
			slog.Warn("Workspace index rebuild failed", "error", err)
			return util.NewErrorMsg(err)
		}
		files, _ := store.CountFiles(ctx)
		symbols, _ := store.CountSymbols(ctx)
		docs, _ := store.CountDocs(ctx)
		return util.NewInfoMsg(fmt.Sprintf("Workspace index rebuilt: %d files, %d symbols, %d docs", files, symbols, docs))
	}
}

// it brings it to the front. Otherwise, it will list all the sessions and open
// the dialog.
func (m *UI) openSessionsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.SessionsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.SessionsID)
		return nil
	}

	selectedSessionID := ""
	if m.session != nil {
		selectedSessionID = m.session.ID
	}

	dialog, err := dialog.NewSessions(m.com, selectedSessionID)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(dialog)
	return nil
}

// openCronSessionsDialog opens the scheduled job sessions dialog.
func (m *UI) openCronSessionsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.CronSessionsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.CronSessionsID)
		return nil
	}

	selectedSessionID := ""
	if m.session != nil {
		selectedSessionID = m.session.ID
	}

	dialog, err := dialog.NewCronSessions(m.com, selectedSessionID)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(dialog)
	return nil
}

// openCronJobsDialog opens the scheduled jobs dialog.
func (m *UI) openCronJobsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.CronJobsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.CronJobsID)
		return nil
	}

	dialog, err := dialog.NewJobs(m.com)
	if err != nil {
		return util.ReportError(err)
	}

	m.dialog.OpenDialog(dialog)
	return nil
}

// openSkillsDialog opens the skills dialog.
func (m *UI) openSkillsDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.SkillsID) {
		// Bring to front
		m.dialog.BringToFront(dialog.SkillsID)
		return nil
	}

	m.dialog.OpenDialog(dialog.NewSkills(m.com))
	return nil
}

// openMCPManagementDialog opens the MCP management dialog.
func (m *UI) openMCPManagementDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.MCPManagementID) {
		// Bring to front
		m.dialog.BringToFront(dialog.MCPManagementID)
		return nil
	}

	m.dialog.OpenDialog(dialog.NewMCPManagement(m.com))
	return nil
}

// openFilesDialog opens the file picker dialog.
func (m *UI) openFilesDialog() tea.Cmd {
	if m.dialog.ContainsDialog(dialog.FilePickerID) {
		// Bring to front
		m.dialog.BringToFront(dialog.FilePickerID)
		return nil
	}

	filePicker, cmd := dialog.NewFilePicker(m.com)
	filePicker.SetImageCapabilities(&m.caps)
	m.dialog.OpenDialog(filePicker)

	return cmd
}

// openPermissionsDialog opens the permissions dialog for a permission request.
func (m *UI) openPermissionsDialog(perm permission.PermissionRequest) tea.Cmd {
	// Close any existing permissions dialog first.
	m.dialog.CloseDialog(dialog.PermissionsID)

	// Get diff mode from config.
	var opts []dialog.PermissionsOption
	if diffMode := m.com.Config().Options.TUI.DiffMode; diffMode != "" {
		opts = append(opts, dialog.WithDiffMode(diffMode == "split"))
	}

	permDialog := dialog.NewPermissions(m.com, perm, opts...)
	m.dialog.OpenDialogWithGrace(permDialog)
	return nil
}

// handlePermissionNotification updates tool items when permission state changes.
func (m *UI) handlePermissionNotification(notification permission.PermissionNotification) {
	if toolItem := m.chat.MessageItem(notification.ToolCallID); toolItem != nil {
		if permItem, ok := toolItem.(chat.ToolMessageItem); ok {
			if notification.Granted {
				permItem.SetStatus(chat.ToolStatusRunning)
			} else {
				permItem.SetStatus(chat.ToolStatusAwaitingPermission)
			}
		}
	}

	// If this notification reflects a final resolution (granted or denied),
	// dismiss any open permissions dialog whose request ID matches. The ID
	// is required: notifications without one (auto-approve shortcuts) or
	// carrying a different request's ID (e.g. the execute-permission grant
	// that precedes a sandbox escalation prompt on the same tool call) must
	// never close this dialog. This covers the case where another client
	// resolved the request remotely.
	if !notification.Granted && !notification.Denied {
		return
	}
	if notification.RequestID == "" {
		return
	}
	if d := m.dialog.Dialog(dialog.PermissionsID); d != nil {
		if perm, ok := d.(*dialog.Permissions); ok && perm.RequestID() == notification.RequestID {
			m.dialog.CloseDialog(dialog.PermissionsID)
		}
	}
}

// handleAgentNotification translates domain agent events into desktop
// notifications using the UI notification backend.
func (m *UI) handleAgentNotification(n notify.Notification) tea.Cmd {
	switch n.Type {
	case notify.TypeAgentFinished:
		m.randomizePlaceholders()
		var cmds []tea.Cmd
		cmds = append(cmds, m.sendNotification(notification.Notification{
			Title:   "Phosphor is waiting...",
			Message: fmt.Sprintf("Agent's turn completed in \"%s\"", n.SessionTitle),
		}))
		return tea.Batch(cmds...)
	case notify.TypeReAuthenticate:
		return m.handleReAuthenticate(n.ProviderID)
	case notify.TypeGoalContinue:
		m.workingPlaceholder = "Continuing goal..."
		return nil
	case notify.TypeGoalPaused:
		m.workingPlaceholder = "Goal paused"
		msg := "Goal paused at the continuation limit."
		if n.Message != "" {
			msg = n.Message
		}
		return tea.Batch(
			util.ReportWarn(msg),
			m.sendNotification(notification.Notification{
				Title:   "Goal paused",
				Message: fmt.Sprintf("Goal paused in \"%s\" — review progress, then open the Commands menu (Ctrl+P) and choose \"Resume Goal\".", n.SessionTitle),
			}),
		)
	case notify.TypeAttachmentStripped:
		msg := "Some attachments were not sent to the model."
		if n.Message != "" {
			msg = n.Message
		}
		return tea.Batch(
			util.ReportWarn(msg),
			m.sendNotification(notification.Notification{
				Title:   "Attachments not supported",
				Message: msg,
			}),
		)
	default:
		return nil
	}
}

func (m *UI) handleReAuthenticate(providerID string) tea.Cmd {
	cfg := m.com.Config()
	if cfg == nil {
		return nil
	}
	providerCfg, ok := cfg.Providers.Get(providerID)
	if !ok {
		return nil
	}
	agentCfg, ok := cfg.Agents[config.AgentSystem]
	if !ok {
		return nil
	}
	return m.openAuthenticationDialog(providerCfg.ToProvider(), cfg.Models[agentCfg.Model], agentCfg.Model)
}

// newSession clears the current session state and prepares for a new session.
// The actual session creation happens when the user sends their first message.
// Returns a command to reload prompt history.
func (m *UI) newSession() tea.Cmd {
	if !m.hasSession() {
		return nil
	}

	m.session = nil
	m.currentGoal = nil
	m.sessionFiles = nil
	m.sessionFileReads = nil
	m.setState(uiLanding, uiFocusEditor)
	m.textarea.Focus()
	m.chat.Blur()
	m.chat.ClearMessages()
	m.pillsExpanded = false
	m.pillsAutoExpanded = false
	m.promptQueue = 0
	m.pillsView = ""
	m.historyReset()
	agenttools.ResetCache()
	return tea.Batch(
		func() tea.Msg {
			m.com.Workspace.LSPStopAll(context.Background())
			return nil
		},
		m.loadPromptHistory(),
		m.reportCurrentSession(""),
	)
}

// handlePasteMsg handles a paste message.
func (m *UI) handlePasteMsg(msg tea.PasteMsg) tea.Cmd {
	// Normalize \r\n before the textarea sanitizer sees it.
	msg.Content = strings.ReplaceAll(msg.Content, "\r\n", "\n")
	// Strip null bytes which can be introduced by some terminals/clipboard formats on Windows.
	msg.Content = strings.ReplaceAll(msg.Content, "\x00", "")

	if m.dialog.HasDialogs() {
		return m.handleDialogMsg(msg)
	}

	if m.focus != uiFocusEditor {
		return nil
	}

	if hasPasteExceededThreshold(msg) {
		return func() tea.Msg {
			content := []byte(msg.Content)
			slog.Info("handlePasteMsg: long paste detected",
				"content_len", len(content),
				"content_preview", string(content[:min(200, len(content))]),
			)
			if int64(len(content)) > common.MaxAttachmentSize {
				return util.ReportWarn("Paste is too big (>5mb)")
			}
			dataDir := m.com.Workspace.Config().Options.DataDirectory
			attachDir := filepath.Join(dataDir, "attachments")
			if err := os.MkdirAll(attachDir, 0o700); err != nil {
				return util.ReportError(fmt.Errorf("failed to create attachments directory: %w", err))
			}
			name := fmt.Sprintf("paste_%d.txt", m.pasteIdx())
			filePath := filepath.Join(attachDir, name)
			if err := os.WriteFile(filePath, content, 0o600); err != nil {
				return util.ReportError(fmt.Errorf("failed to write paste to disk: %w", err))
			}
			mimeBufferSize := min(512, len(content))
			mimeType := http.DetectContentType(content[:mimeBufferSize])
			// If MIME type detection returned application/octet-stream but the
			// file extension suggests a text type, use text/plain instead.
			// This ensures IsText() returns true for pasted text content.
			if mimeType == "application/octet-stream" && strings.HasSuffix(name, ".txt") {
				mimeType = "text/plain"
			}
			attach := message.Attachment{
				FileName: name,
				FilePath: filePath,
				MimeType: mimeType,
				Content:  content,
			}
			slog.Info("handlePasteMsg: creating attachment",
				"file_name", attach.FileName,
				"file_path", attach.FilePath,
				"mime_type", attach.MimeType,
				"content_len", len(attach.Content),
			)
			return attach
		}
	}

	// Attempt to parse pasted content as file paths. If possible to parse,
	// all files exist and are valid, add as attachments.
	// Otherwise, paste as text.
	paths := fsext.ParsePastedFiles(msg.Content)
	allExistsAndValid := func() bool {
		if len(paths) == 0 {
			return false
		}
		for _, path := range paths {
			if _, err := os.Stat(path); os.IsNotExist(err) {
				return false
			}

			lowerPath := strings.ToLower(path)
			isValid := false
			for _, ext := range common.AllowedImageTypes {
				if strings.HasSuffix(lowerPath, ext) {
					isValid = true
					break
				}
			}
			if !isValid {
				return false
			}
		}
		return true
	}
	if !allExistsAndValid() {
		prevHeight := m.textarea.Height()
		return m.updateTextareaWithPrevHeight(msg, prevHeight)
	}

	var cmds []tea.Cmd
	for _, path := range paths {
		cmds = append(cmds, m.handleFilePathPaste(path))
	}
	return tea.Batch(cmds...)
}

func hasPasteExceededThreshold(msg tea.PasteMsg) bool {
	var (
		lineCount = 0
		colCount  = 0
	)
	for line := range strings.SplitSeq(msg.Content, "\n") {
		lineCount++
		colCount = max(colCount, len(line))

		if lineCount > pasteLinesThreshold || colCount > pasteColsThreshold {
			return true
		}
	}
	return false
}

// handleFilePathPaste handles a pasted file path.
func (m *UI) handleFilePathPaste(path string) tea.Cmd {
	return func() tea.Msg {
		fileInfo, err := os.Stat(path)
		if err != nil {
			return util.ReportError(err)
		}
		if fileInfo.IsDir() {
			return util.ReportWarn("Cannot attach a directory")
		}
		if fileInfo.Size() > common.MaxAttachmentSize {
			return util.ReportWarn("File is too big (>5mb)")
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return util.ReportError(err)
		}

		mimeBufferSize := min(512, len(content))
		mimeType := http.DetectContentType(content[:mimeBufferSize])
		fileName := filepath.Base(path)
		return message.Attachment{
			FilePath: path,
			FileName: fileName,
			MimeType: mimeType,
			Content:  content,
		}
	}
}

// pasteImageFromClipboard reads image data from the system clipboard and
// creates an attachment. If no image data is found, it falls back to
// interpreting clipboard text as a file path.
func (m *UI) pasteImageFromClipboard() tea.Msg {
	imageData, err := clipboard.Read(clipboard.FormatImage)
	if int64(len(imageData)) > common.MaxAttachmentSize {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  "File too large, max 5MB",
		}
	}
	name := fmt.Sprintf("paste_%d.png", m.pasteIdx())
	if err == nil {
		return message.Attachment{
			FilePath: name,
			FileName: name,
			MimeType: mimeOf(imageData),
			Content:  imageData,
		}
	}

	textData, textErr := clipboard.Read(clipboard.FormatText)
	if textErr != nil || len(textData) == 0 {
		return nil // Clipboard is empty or does not contain an image
	}

	path := strings.TrimSpace(string(textData))
	path = strings.ReplaceAll(path, "\\ ", " ")
	if _, statErr := os.Stat(path); statErr != nil {
		return nil // Clipboard does not contain an image or valid file path
	}

	lowerPath := strings.ToLower(path)
	isAllowed := false
	for _, ext := range common.AllowedImageTypes {
		if strings.HasSuffix(lowerPath, ext) {
			isAllowed = true
			break
		}
	}
	if !isAllowed {
		return util.NewInfoMsg("File type is not a supported image format")
	}

	fileInfo, statErr := os.Stat(path)
	if statErr != nil {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  fmt.Sprintf("Unable to read file: %v", statErr),
		}
	}
	if fileInfo.Size() > common.MaxAttachmentSize {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  "File too large, max 5MB",
		}
	}

	content, readErr := os.ReadFile(path)
	if readErr != nil {
		return util.InfoMsg{
			Type: util.InfoTypeError,
			Msg:  fmt.Sprintf("Unable to read file: %v", readErr),
		}
	}

	return message.Attachment{
		FilePath: path,
		FileName: filepath.Base(path),
		MimeType: mimeOf(content),
		Content:  content,
	}
}

var pasteRE = regexp.MustCompile(`paste_(\d+).txt`)

func (m *UI) pasteIdx() int {
	result := 0
	for _, at := range m.attachments.List() {
		found := pasteRE.FindStringSubmatch(at.FileName)
		if len(found) == 0 {
			continue
		}
		idx, err := strconv.Atoi(found[1])
		if err == nil {
			result = max(result, idx)
		}
	}
	return result + 1
}

// drawSessionDetails draws the session details in compact mode.
func (m *UI) drawSessionDetails(scr uv.Screen, area uv.Rectangle) {
	if m.session == nil {
		return
	}

	s := m.com.Styles

	width := area.Dx() - s.CompactDetails.View.GetHorizontalFrameSize()
	height := area.Dy() - s.CompactDetails.View.GetVerticalFrameSize()

	title := s.CompactDetails.Title.Width(width).MaxHeight(2).Render(m.session.Title)
	blocks := []string{
		title,
		"",
		m.modelInfo(width),
		"",
	}

	detailsHeader := lipgloss.JoinVertical(
		lipgloss.Left,
		blocks...,
	)

	version := s.CompactDetails.Version.Width(width).AlignHorizontal(lipgloss.Right).Render(version.Version)

	remainingHeight := height - lipgloss.Height(detailsHeader) - lipgloss.Height(version)

	const maxSectionWidth = 50
	sectionWidth := max(1, min(maxSectionWidth, width/4-2)) // account for spacing between sections
	maxItemsPerSection := remainingHeight - 3               // Account for section title and spacing

	lspSection := m.lspInfo(sectionWidth, maxItemsPerSection, false)
	mcpSection := m.mcpInfo(sectionWidth, maxItemsPerSection, false)
	skillsSection := m.skillsInfo(sectionWidth, maxItemsPerSection, false)
	filesSection := m.filesInfo(m.com.Workspace.WorkingDir(), sectionWidth, maxItemsPerSection, false)
	sections := lipgloss.JoinHorizontal(lipgloss.Top, filesSection, " ", lspSection, " ", mcpSection, " ", skillsSection)
	uv.NewStyledString(
		s.CompactDetails.View.
			Width(area.Dx()).
			Render(
				lipgloss.JoinVertical(
					lipgloss.Left,
					detailsHeader,
					sections,
					version,
				),
			),
	).Draw(scr, area)
}

func (m *UI) runMCPPrompt(clientID, promptID string, arguments map[string]string) tea.Cmd {
	load := func() tea.Msg {
		prompt, err := m.com.Workspace.GetMCPPrompt(clientID, promptID, arguments)
		if err != nil {
			// TODO: make this better
			return util.ReportError(err)()
		}

		if prompt == "" {
			return nil
		}
		return sendMessageMsg{
			Content: prompt,
		}
	}

	var cmds []tea.Cmd
	if cmd := m.dialog.StartLoading(); cmd != nil {
		cmds = append(cmds, cmd)
	}
	cmds = append(cmds, load, func() tea.Msg {
		return closeDialogMsg{}
	})

	return tea.Sequence(cmds...)
}

func (m *UI) handleStateChanged() tea.Cmd {
	return func() tea.Msg {
		m.com.Workspace.UpdateAgentModel(context.Background())
		return mcpStateChangedMsg{
			states: m.com.Workspace.MCPGetStates(),
		}
	}
}

func handleMCPPromptsEvent(ws workspace.Workspace, name string) tea.Cmd {
	return func() tea.Msg {
		ws.MCPRefreshPrompts(context.Background(), name)
		return nil
	}
}

func handleMCPToolsEvent(ws workspace.Workspace, name string) tea.Cmd {
	return func() tea.Msg {
		ws.RefreshMCPTools(context.Background(), name)
		return nil
	}
}

func handleMCPResourcesEvent(ws workspace.Workspace, name string) tea.Cmd {
	return func() tea.Msg {
		ws.MCPRefreshResources(context.Background(), name)
		return nil
	}
}

func (m *UI) copyChatHighlight() tea.Cmd {
	text := m.chat.HighlightContent()
	return common.CopyToClipboardWithCallback(
		text,
		"Selected text copied to clipboard",
		func() tea.Msg {
			m.chat.ClearMouse()
			return nil
		},
	)
}

func (m *UI) enableDockerMCP() tea.Msg {
	ctx := context.Background()
	if err := m.com.Workspace.EnableDockerMCP(ctx); err != nil {
		return util.ReportError(err)()
	}

	return util.NewInfoMsg("Docker MCP enabled and started successfully")
}

func (m *UI) disableDockerMCP() tea.Msg {
	if err := m.com.Workspace.DisableDockerMCP(); err != nil {
		return util.ReportError(err)()
	}

	return util.NewInfoMsg("Docker MCP disabled successfully")
}

func (m *UI) toggleMCPServer(msg dialog.ActionToggleMCPServer) tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		err := m.com.Workspace.ToggleMCPServer(ctx, msg.Name, msg.Enable)
		if err != nil {
			return util.NewErrorMsg(fmt.Errorf("failed to toggle MCP server %s: %w", msg.Name, err))
		}

		action := "enabled"
		if !msg.Enable {
			action = "disabled"
		}
		return util.NewInfoMsg(fmt.Sprintf("MCP server %s %s", msg.Name, action))
	}
}

func (m *UI) restartMCPServer(msg dialog.ActionRestartMCPServer) tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		err := m.com.Workspace.RestartMCPServer(ctx, msg.Name)
		if err != nil {
			return util.NewErrorMsg(fmt.Errorf("failed to restart MCP server %s: %w", msg.Name, err))
		}

		return util.NewInfoMsg(fmt.Sprintf("MCP server %s restarted successfully", msg.Name))
	}
}

// renderLogo renders the application logo with the given styles and dimensions.
func renderLogo(t *styles.Styles, appTitle, figletFont string, figletSolid bool, compact, hyper bool, width int) string {
	return logo.Render(t.Logo.GradCanvas, version.Version, compact, logo.Opts{
		FieldColor:   t.Logo.FieldColor,
		TitleColorA:  t.Logo.TitleColorA,
		TitleColorB:  t.Logo.TitleColorB,
		CharmColor:   t.Logo.CharmColor,
		VersionColor: t.Logo.VersionColor,
		Width:        width,
		Hyper:        hyper,
		AppTitle:     appTitle,
		FigletFont:   figletFont,
		FigletSolid:  figletSolid,
	})
}
