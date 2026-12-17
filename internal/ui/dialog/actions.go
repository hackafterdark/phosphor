package dialog

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"
	"charm.land/catwalk/pkg/catwalk"
	"github.com/hackafterdark/phosphor/internal/commands"
	"github.com/hackafterdark/phosphor/internal/oauth"
	"github.com/hackafterdark/phosphor/internal/ui/common"
	"github.com/hackafterdark/phosphor/internal/ui/util"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/message"
	"github.com/hackafterdark/phosphor/pkg/permission"
	"github.com/hackafterdark/phosphor/pkg/session"
	"github.com/hackafterdark/phosphor/pkg/skills"
)

// ActionClose is a message to close the current dialog.
type ActionClose struct{}

// ActionQuit is a message to quit the application.
type ActionQuit = tea.QuitMsg

// ActionOpenDialog is a message to open a dialog.
type ActionOpenDialog struct {
	DialogID string
}

// ActionSelectSession is a message indicating a session has been selected.
type ActionSelectSession struct {
	Session session.Session
}

// ActionSelectModel is a message indicating a model has been selected.
type ActionSelectModel struct {
	Provider       catwalk.Provider
	Model          config.SelectedModel
	ModelType      config.SelectedModelType
	ReAuthenticate bool
}

// Messages for commands
type (
	ActionNewSession              struct{}
	ActionToggleHelp              struct{}
	ActionToggleCompactMode       struct{}
	ActionTogglePills             struct{}
	ActionExternalEditor          struct{}
	ActionToggleYoloMode          struct{}
	ActionToggleNotifications     struct{}
	ActionSelectNotificationStyle struct {
		Style string
	}
	ActionToggleTransparentBackground struct{}
	// ActionSetThinkingVisible is emitted by the preferences dialog to set
	// thinking visibility to an explicit value.
	ActionSetThinkingVisible struct {
		Visible bool
	}
	// ActionSetCompactMode is emitted by the preferences dialog to force the
	// compact layout on or off to an explicit value.
	ActionSetCompactMode struct {
		Enabled bool
	}
	// ActionSetToolOutputMode is emitted by the preferences dialog to set the
	// result body display mode for one tool (empty Tool sets the default).
	ActionSetToolOutputMode struct {
		Tool string
		Mode config.ToolOutputMode
	}
	// ActionSetToolOutputLimit is emitted by the preferences dialog to set
	// the short-mode line cap for tool output.
	ActionSetToolOutputLimit struct {
		Limit int
	}
	// ActionSetTheme is emitted by the theme selector dialog to activate a
	// theme by name. An empty Name selects the provider-based default.
	ActionSetTheme struct {
		Name string
	}
	ActionInitializeProject struct{}
	ActionSummarize         struct {
		SessionID string
	}
	ActionClearPrompt struct{}
	// ActionModelSettings is a message indicating the user saved model
	// settings from the model settings dialog. Text fields are always set
	// (nil clears the override); Thinking, EnableThinking, and
	// ReasoningEffort are only set when the active model supports them.
	ActionModelSettings struct {
		Thinking          *bool
		EnableThinking    *string
		ReasoningEffort   *string
		Temperature       *float64
		TopP              *float64
		TopK              *int64
		MinP              *float64
		PresencePenalty   *float64
		RepetitionPenalty *float64
		MaxTokens         *int64
		MaxThinkingTokens *int64
	}
	ActionPermissionResponse struct {
		Permission permission.PermissionRequest
		Action     PermissionAction
	}
	// ActionRunCustomCommand is a message to run a custom command.
	ActionRunCustomCommand struct {
		Content   string
		Arguments []commands.Argument
		Args      map[string]string // Actual argument values
		Skill     *skills.Skill     // Set when this is a skill command
	}
	// ActionAttachSkill is sent when a skill is selected from the commands
	// dialog to be attached to the conversation as a markdown attachment.
	ActionAttachSkill struct {
		ID   string
		Name string
	}
	// ActionRunMCPPrompt is a message to run a custom command.
	ActionRunMCPPrompt struct {
		Title       string
		Description string
		PromptID    string
		ClientID    string
		Arguments   []commands.Argument
		Args        map[string]string // Actual argument values
	}
	// ActionRunSlashCommand is a message to run a slash command (with its
	// arguments) as if the user had typed it into the editor. It is how the
	// command menu dispatches the /memory family without leaving the dialog
	// surface: the model routes it through the same slash dispatcher, so the
	// menu and the editor can never disagree about what a command does.
	ActionRunSlashCommand struct {
		Line string
	}
	// ActionEnableDockerMCP is a message to enable Docker MCP.
	ActionEnableDockerMCP struct{}
	// ActionDisableDockerMCP is a message to disable Docker MCP.
	ActionDisableDockerMCP struct{}
	// ActionSetGoal is a message to set a new goal objective.
	ActionSetGoal struct {
		Args map[string]string
	}
	// ActionGoalClear is a message to clear the current goal.
	ActionGoalClear struct{}
	// ActionGoalPause is a message to pause the current goal.
	ActionGoalPause struct{}
	// ActionGoalResume is a message to resume the current paused goal.
	ActionGoalResume struct{}
	// ActionSetStructuralSearchLanguages is a message to set the structural
	// search languages filter at the workspace level. Languages is the list of
	// selected language IDs; an empty list means "all languages".
	ActionSetStructuralSearchLanguages struct {
		Languages []string
	}
	// ActionPruneSessions is a message to bulk delete old sessions.
	ActionPruneSessions struct{}
	// ActionPruneDays is a message to bulk delete old sessions with a specific
	// number of days.
	ActionPruneDays struct {
		Days int
	}
	// ActionCheckUpdates is emitted by the "Check for Updates" command-menu
	// item. The model runs the update check/install asynchronously and reports
	// the outcome as a status message.
	ActionCheckUpdates struct{}
)

// Messages for API key input dialog.
type (
	ActionChangeAPIKeyState struct {
		State APIKeyInputState
	}
)

// Messages for OAuth2 device flow dialog.
type (
	// ActionInitiateOAuth is sent when the device auth is initiated
	// successfully.
	ActionInitiateOAuth struct {
		DeviceCode      string
		UserCode        string
		ExpiresIn       int
		VerificationURL string
		Interval        int
	}

	// ActionCompleteOAuth is sent when the device flow completes successfully.
	ActionCompleteOAuth struct {
		Token *oauth.Token
	}

	// ActionOAuthErrored is sent when the device flow encounters an error.
	ActionOAuthErrored struct {
		Error error
	}

	// ActionOAuthAPIKeyFallback is sent when the user dismisses an OAuth
	// device flow for a provider that also authenticates with an API key,
	// so the UI can fall back to API-key entry instead of leaving the user
	// with no way to authenticate.
	ActionOAuthAPIKeyFallback struct {
		Provider  catwalk.Provider
		Model     config.SelectedModel
		ModelType config.SelectedModelType
	}
)

// ActionUpdateAttachment is sent when the content of an attachment is updated in the preview dialog.
type ActionUpdateAttachment struct {
	FilePath string
	Content  []byte
}

// ActionCmd represents an action that carries a [tea.Cmd] to be passed to the
// Bubble Tea program loop.
type ActionCmd struct {
	Cmd tea.Cmd
}

// ActionFilePickerSelected is a message indicating a file has been selected in
// the file picker dialog.
type ActionFilePickerSelected struct {
	Path string
}

// Cmd returns a command that reads the file at path and sends a
// [message.Attachement] to the program.
func (a ActionFilePickerSelected) Cmd() tea.Cmd {
	path := a.Path
	if path == "" {
		return nil
	}
	return func() tea.Msg {
		isFileLarge, err := common.IsFileTooBig(path, common.MaxAttachmentSize)
		if err != nil {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  fmt.Sprintf("unable to read the image: %v", err),
			}
		}
		if isFileLarge {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  "file too large, max 5MB",
			}
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return util.InfoMsg{
				Type: util.InfoTypeError,
				Msg:  fmt.Sprintf("unable to read the image: %v", err),
			}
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
