package model

import (
	"context"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/pkg/catwalk"
	"charm.land/lipgloss/v2"
	"github.com/hackafterdark/phosphor/internal/ui/attachments"
	"github.com/hackafterdark/phosphor/internal/ui/common"
	"github.com/hackafterdark/phosphor/internal/ui/completions"
	"github.com/hackafterdark/phosphor/internal/ui/dialog"
	uistyles "github.com/hackafterdark/phosphor/internal/ui/styles"
	"github.com/hackafterdark/phosphor/internal/workspace"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/csync"
	"github.com/hackafterdark/phosphor/pkg/message"
	"github.com/hackafterdark/phosphor/pkg/session"
	"github.com/stretchr/testify/require"
)

func TestCurrentModelSupportsImages(t *testing.T) {
	t.Parallel()

	t.Run("returns false when config is nil", func(t *testing.T) {
		t.Parallel()

		ui := newTestUIWithConfig(t, nil)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns false when coder agent is missing", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[string, config.ProviderConfig](),
			Agents:    map[string]config.Agent{},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns false when model is not found", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[string, config.ProviderConfig](),
			Agents: map[string]config.Agent{
				config.AgentSystem: {Model: config.SelectedModelTypeLarge},
			},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns true when current model supports images", func(t *testing.T) {
		t.Parallel()

		providers := csync.NewMap[string, config.ProviderConfig]()
		providers.Set("test-provider", config.ProviderConfig{
			ID: "test-provider",
			Models: []catwalk.Model{
				{ID: "test-model", SupportsImages: true},
			},
		})

		cfg := &config.Config{
			Models: map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {
					Provider: "test-provider",
					Model:    "test-model",
				},
			},
			Providers: providers,
			Agents: map[string]config.Agent{
				config.AgentSystem: {Model: config.SelectedModelTypeLarge},
			},
		}

		ui := newTestUIWithConfig(t, cfg)
		require.True(t, ui.currentModelSupportsImages())
	})
}

func TestUI_HandleSlashCommand_SanitizesState(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
	}
	ui.registerSlashCommands()

	ui.dialog = dialog.NewOverlay()
	ui.slashMode = true
	ui.completionsOpen = true
	ui.completions = completions.New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())

	// Call handleSlashCommand with a valid slash command.
	ui.handleSlashCommand("/menu")

	// Verify that slashMode is now false, and completions are closed (completionsOpen is false).
	require.False(t, ui.slashMode)
	require.False(t, ui.completionsOpen)
}

func TestUI_HandleSlashCommand_StatsOpensDialog(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
	}
	ui.registerSlashCommands()

	ui.dialog = dialog.NewOverlay()
	ui.slashMode = true
	ui.completionsOpen = true
	ui.completions = completions.New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())

	// Call handleSlashCommand with /stats.
	cmd := ui.handleSlashCommand("/stats")
	require.NotNil(t, cmd)

	// Verify that the dialog overlay now contains the usage stats dialog.
	require.True(t, ui.dialog.ContainsDialog(dialog.UsageID))
	require.False(t, ui.slashMode)
	require.False(t, ui.completionsOpen)
}

func newTestUIWithConfig(t *testing.T, cfg *config.Config) *UI {
	t.Helper()

	return &UI{
		com: &common.Common{
			Workspace: &testWorkspace{cfg: cfg},
		},
	}
}

// testWorkspace is a minimal [workspace.Workspace] stub for unit tests.
type testWorkspace struct {
	workspace.Workspace
	cfg             *config.Config
	agentIsReady    bool
	agentIsBusy     bool
	runCalled       bool
	lastPrompt      string
	queuedPrompts   int
	queueCleared    bool
	summarizeCalled bool
	summarizeSessID string
}

func (w *testWorkspace) Config() *config.Config {
	return w.cfg
}

func (w *testWorkspace) AgentIsReady() bool {
	return w.agentIsReady
}

func (w *testWorkspace) AgentIsBusy() bool {
	return w.agentIsBusy
}

func (w *testWorkspace) AgentQueuedPrompts(sessionID string) int {
	return w.queuedPrompts
}

func (w *testWorkspace) AgentQueuedPromptsList(sessionID string) []string {
	return nil
}

func (w *testWorkspace) AgentClearQueue(sessionID string) {
	w.queueCleared = true
	w.queuedPrompts = 0
}

func (w *testWorkspace) AgentCancel(sessionID string) {
	w.queueCleared = true
	w.queuedPrompts = 0
}

func (w *testWorkspace) ListUserMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return nil, nil
}

func (w *testWorkspace) PermissionSkipRequests() bool {
	return false
}

func (w *testWorkspace) AgentRun(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) error {
	w.runCalled = true
	w.lastPrompt = prompt
	return nil
}

func (w *testWorkspace) AgentSummarize(ctx context.Context, sessionID string) error {
	w.summarizeCalled = true
	w.summarizeSessID = sessionID
	return nil
}

func TestUI_HandleSlashCommand_LearnSubmitsMessage(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{
		agentIsReady: true,
	}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
	}
	ui.registerSlashCommands()

	// Setup active session so sendMessage doesn't try to call CreateSession.
	ui.session = &session.Session{ID: "test-session-123"}

	ui.dialog = dialog.NewOverlay()
	ui.slashMode = true
	ui.completionsOpen = true
	ui.completions = completions.New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())

	// Call handleSlashCommand with /learn and a URL.
	cmd := ui.handleSlashCommand("/learn https://example.com/docs")
	require.NotNil(t, cmd)

	// Verify state sanitization.
	require.False(t, ui.slashMode)
	require.False(t, ui.completionsOpen)

	// Call handleSlashCommand with /learn and no arguments (should warn).
	ui.slashMode = true
	cmdWarn := ui.handleSlashCommand("/learn")
	require.NotNil(t, cmdWarn)
}
func TestUI_HandleSlashCommand_CompactTriggersSummarize(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
	}
	ui.registerSlashCommands()

	// Setup active session so compact doesn't warn about missing session.
	ui.session = &session.Session{ID: "test-session-123"}
	ui.dialog = dialog.NewOverlay()
	ui.slashMode = true
	ui.completionsOpen = true
	ui.completions = completions.New(lipgloss.NewStyle(), lipgloss.NewStyle(), lipgloss.NewStyle())

	// Call handleSlashCommand with /compact.
	cmd := ui.handleSlashCommand("/compact")
	require.NotNil(t, cmd)

	// Verify state sanitization.
	require.False(t, ui.slashMode)
	require.False(t, ui.completionsOpen)

	// Running the returned command must actually trigger session summarization.
	cmd()
	require.True(t, tw.summarizeCalled)
	require.Equal(t, "test-session-123", tw.summarizeSessID)
}

func TestUI_IsCompleteSlashCommand(t *testing.T) {
	t.Parallel()

	ui := &UI{}
	ui.registerSlashCommands()

	tests := []struct {
		value string
		want  bool
	}{
		{"/compact", true},  // no-argument command, fires on first Enter
		{"/compact ", true}, // trailing whitespace is trimmed by caller
		{"/compact extra", false},
		{"/learn", false}, // requires an argument
		{"/learn https://x", false},
		{"/", false},
		{"//", false},
		{"/bogus", false},
		{"hello", false},
	}
	for _, tt := range tests {
		require.Equal(t, tt.want, ui.isCompleteSlashCommand(strings.TrimSpace(tt.value)), tt.value)
	}
}

func TestUI_SendMessage_IgnoresDuplicateWhileUserMessageAwaited(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{agentIsReady: true}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
		keyMap: DefaultKeyMap(),
	}
	ta := textarea.New()
	ui.textarea = ta
	ui.dialog = dialog.NewOverlay()
	ui.session = &session.Session{ID: "test-session-123"}
	ui.attachments = attachments.New(nil, attachments.Keymap{})
	ui.state = uiChat
	ui.focus = uiFocusEditor

	// Type a prompt into textarea.
	ui.textarea.SetValue("hello world")

	// First Enter keypress should process message and set userMessageAwaited to true.
	msgEnter := tea.KeyPressMsg{Code: tea.KeyEnter}
	ui.Update(msgEnter)

	require.True(t, ui.userMessageAwaited)

	// A second rapid Enter keypress should be ignored while userMessageAwaited is true.
	tw.runCalled = false
	ui.Update(msgEnter)

	require.False(t, tw.runCalled, "AgentRun should not be called again on rapid duplicate Enter keypress")
	require.True(t, ui.userMessageAwaited)
}

func TestUI_SendMessage_EmptyPromptDoesNotLockUserMessageAwaited(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{agentIsReady: true}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
		keyMap: DefaultKeyMap(),
	}
	ta := textarea.New()
	ui.textarea = ta
	ui.dialog = dialog.NewOverlay()
	ui.session = &session.Session{ID: "test-session-123"}
	ui.attachments = attachments.New(nil, attachments.Keymap{})
	ui.state = uiChat
	ui.focus = uiFocusEditor

	// Empty prompt
	ui.textarea.SetValue("")

	msgEnter := tea.KeyPressMsg{Code: tea.KeyEnter}
	ui.Update(msgEnter)

	require.False(t, ui.userMessageAwaited, "Empty prompt should not set userMessageAwaited to true")
}

// runBatchMsg executes the commands inside a tea.BatchMsg, which is what
// tea.Batch hands back for the runtime to process concurrently. Nested
// batches are processed too. Tests that need side effects from a returned
// command must run them explicitly.
func runBatchMsg(t *testing.T, msg tea.Msg) {
	t.Helper()
	batch, ok := msg.(tea.BatchMsg)
	if !ok {
		return
	}
	for _, c := range batch {
		if c != nil {
			runBatchMsg(t, c())
		}
	}
}

func TestUI_SendMessage_BusyAgentDoesNotLatchUserMessageAwaited(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{agentIsReady: true, agentIsBusy: true}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
		keyMap: DefaultKeyMap(),
	}
	ui.textarea = textarea.New()
	ui.dialog = dialog.NewOverlay()
	ui.session = &session.Session{ID: "test-session-123"}
	ui.attachments = attachments.New(nil, attachments.Keymap{})
	ui.state = uiChat
	ui.focus = uiFocusEditor

	// A prompt sent while the agent is busy is queued and will not echo
	// into the chat until the current turn ends, so the send gate must not
	// latch — otherwise every later Enter is swallowed.
	ui.textarea.SetValue("first queued prompt")
	_, cmd := ui.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, ui.userMessageAwaited, "Send gate must not latch while the agent is busy")
	if cmd != nil {
		runBatchMsg(t, cmd())
	}
	require.True(t, tw.runCalled, "AgentRun should have been called for the queued prompt")

	// A second prompt typed while the agent is still busy must still send.
	tw.runCalled = false
	ui.textarea.SetValue("second queued prompt")
	_, cmd = ui.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, ui.userMessageAwaited)
	if cmd != nil {
		runBatchMsg(t, cmd())
	}
	require.True(t, tw.runCalled, "Enter should queue another prompt while the agent is busy")
	require.Equal(t, "second queued prompt", tw.lastPrompt)
}

func TestUI_SendMessage_StaleGateDoesNotBlockWhenAgentIdle(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{agentIsReady: true}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
		keyMap: DefaultKeyMap(),
	}
	ui.textarea = textarea.New()
	ui.dialog = dialog.NewOverlay()
	ui.session = &session.Session{ID: "test-session-123"}
	ui.attachments = attachments.New(nil, attachments.Keymap{})
	ui.state = uiChat
	ui.focus = uiFocusEditor

	// Simulate a stuck gate: a previous send's chat echo was lost (e.g.
	// deduped on session reload or dropped on session switch), so the flag
	// is still set while the agent sits idle. Enter must not stay dead.
	ui.userMessageAwaited = true
	ui.textarea.SetValue("next prompt")
	_, cmd := ui.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd != nil {
		runBatchMsg(t, cmd())
	}
	require.True(t, tw.runCalled, "Enter must send while a stale gate flag is set and the agent is idle")
	require.Equal(t, "next prompt", tw.lastPrompt)
}

func TestUI_CancelAgent_ClearingQueueResetsUserMessageAwaited(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{agentIsReady: true, agentIsBusy: true, queuedPrompts: 2}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
		keyMap: DefaultKeyMap(),
	}
	ui.textarea = textarea.New()
	ui.dialog = dialog.NewOverlay()
	ui.session = &session.Session{ID: "test-session-123"}
	ui.attachments = attachments.New(nil, attachments.Keymap{})
	ui.state = uiChat
	ui.focus = uiFocusEditor
	ui.userMessageAwaited = true

	// Esc with a non-empty queue clears the queue; the queued prompts never
	// echo, so the send gate must be dropped or Enter stays dead.
	ui.cancelAgent()
	require.False(t, ui.userMessageAwaited, "Clearing the queue must reset the send gate")
	require.True(t, tw.queueCleared)
	require.Equal(t, 0, tw.queuedPrompts)
}

func TestUI_CancelAgent_CancelResetsUserMessageAwaited(t *testing.T) {
	t.Parallel()

	tw := &testWorkspace{agentIsReady: true, agentIsBusy: true}
	st := uistyles.CharmtonePantera()
	ui := &UI{
		com: &common.Common{
			Workspace: tw,
			Styles:    &st,
		},
		keyMap: DefaultKeyMap(),
	}
	ui.textarea = textarea.New()
	ui.dialog = dialog.NewOverlay()
	ui.session = &session.Session{ID: "test-session-123"}
	ui.attachments = attachments.New(nil, attachments.Keymap{})
	ui.state = uiChat
	ui.focus = uiFocusEditor
	ui.userMessageAwaited = true
	ui.isCanceling = true

	// A real cancel also discards queued prompts, so the send gate must be
	// dropped as well.
	ui.cancelAgent()
	require.False(t, ui.userMessageAwaited, "Cancel must reset the send gate")
	require.True(t, tw.queueCleared)
}
