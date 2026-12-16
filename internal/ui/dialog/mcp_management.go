package dialog

import (
	"fmt"

	"charm.land/bubbles/v2/help"
	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/hackafterdark/phosphor/internal/ui/common"
	"github.com/hackafterdark/phosphor/internal/ui/list"
	"github.com/hackafterdark/phosphor/internal/ui/styles"
	"github.com/hackafterdark/phosphor/pkg/agent/tools/mcp"
)

// MCPManagementID is the identifier for the MCP management dialog.
const MCPManagementID = "mcp_management"

// ActionToggleMCPServer is sent when toggling an MCP server on/off.
type ActionToggleMCPServer struct {
	Name     string
	Enable   bool
}

// ActionRestartMCPServer is sent when restarting an MCP server.
type ActionRestartMCPServer struct {
	Name string
}

// MCPServerItem represents a single MCP server in the management dialog.
type MCPServerItem struct {
	*list.Versioned
	Name        string
	ServerType  string
	State       mcp.State
	Error       error
	ToolCount   int
	PromptCount int
	Disabled    bool
	t           *styles.Styles
	focused     bool
}

var _ Dialog = (*MCPManagement)(nil)
var _ list.FilterableItem = (*MCPServerItem)(nil)

// MCPManagement represents a dialog for managing MCP servers.
type MCPManagement struct {
	com  *common.Common
	help help.Model
	list *list.FilterableList

	keyMap struct {
		Toggle    key.Binding
		Restart   key.Binding
		Next      key.Binding
		Previous  key.Binding
		Close     key.Binding
	}

	width int
}

// NewMCPManagement creates a new MCP management dialog.
func NewMCPManagement(com *common.Common) *MCPManagement {
	m := &MCPManagement{
		com: com,
	}

	h := help.New()
	h.Styles = com.Styles.DialogHelpStyles()
	m.help = h

	m.list = list.NewFilterableList()
	m.list.Focus()

	m.keyMap.Toggle = key.NewBinding(
		key.WithKeys("enter", "space", "ctrl+y"),
		key.WithHelp("enter/space", "toggle"),
	)
	m.keyMap.Restart = key.NewBinding(
		key.WithKeys("r"),
		key.WithHelp("r", "restart"),
	)
	m.keyMap.Next = key.NewBinding(
		key.WithKeys("down", "ctrl+n"),
		key.WithHelp("↓", "next item"),
	)
	m.keyMap.Previous = key.NewBinding(
		key.WithKeys("up", "ctrl+p"),
		key.WithHelp("↑", "previous item"),
	)
	m.keyMap.Close = CloseKey

	m.setItems()
	return m
}

// ID implements Dialog.
func (m *MCPManagement) ID() string {
	return MCPManagementID
}

// HandleMsg implements [Dialog].
func (m *MCPManagement) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, m.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, m.keyMap.Previous):
			m.list.Focus()
			if m.list.IsSelectedFirst() {
				m.list.SelectLast()
				m.list.ScrollToBottom()
				break
			}
			m.list.SelectPrev()
			m.list.ScrollToSelected()
		case key.Matches(msg, m.keyMap.Next):
			m.list.Focus()
			if m.list.IsSelectedLast() {
				m.list.SelectFirst()
				m.list.ScrollToTop()
				break
			}
			m.list.SelectNext()
			m.list.ScrollToSelected()
		case key.Matches(msg, m.keyMap.Toggle):
			if selectedItem := m.list.SelectedItem(); selectedItem != nil {
				if item, ok := selectedItem.(*MCPServerItem); ok && item != nil {
					return ActionToggleMCPServer{
						Name:   item.Name,
						Enable: item.Disabled,
					}
				}
			}
		case key.Matches(msg, m.keyMap.Restart):
			if selectedItem := m.list.SelectedItem(); selectedItem != nil {
				if item, ok := selectedItem.(*MCPServerItem); ok && item != nil {
					return ActionRestartMCPServer{Name: item.Name}
				}
			}
		}
	}
	return nil
}

// Draw implements [Dialog].
func (m *MCPManagement) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := m.com.Styles
	width := max(0, min(defaultDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	height := max(0, min(defaultDialogHeight, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))

	innerWidth := width - t.Dialog.View.GetHorizontalFrameSize()
	heightOffset := t.Dialog.Title.GetVerticalFrameSize() + titleContentHeight +
		1 + // title gap row
		t.Dialog.HelpView.GetVerticalFrameSize() +
		t.Dialog.View.GetVerticalFrameSize()

	const listPadding = 1
	m.list.SetSize(innerWidth-listPadding, height-heightOffset)
	m.help.SetWidth(innerWidth)

	rc := NewRenderContext(t, width)
	rc.Title = "MCP Servers"
	rc.TitleGap = 1

	listView := t.Dialog.List.Height(m.list.Height()).Render(m.list.Render())
	listView = lipgloss.NewStyle().PaddingLeft(listPadding).Render(listView)
	rc.AddPart(listView)
	rc.Help = m.help.View(m)

	view := rc.Render()
	DrawCenterCursor(scr, area, view, nil)
	return nil
}

// ShortHelp implements [help.KeyMap].
func (m *MCPManagement) ShortHelp() []key.Binding {
	return []key.Binding{
		m.keyMap.Toggle,
		m.keyMap.Restart,
		m.keyMap.Next,
		m.keyMap.Previous,
		m.keyMap.Close,
	}
}

// FullHelp implements [help.KeyMap].
func (m *MCPManagement) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{m.keyMap.Toggle, m.keyMap.Restart},
		{m.keyMap.Next, m.keyMap.Previous},
		{m.keyMap.Close},
	}
}

// setItems populates the list with MCP servers from config.
func (m *MCPManagement) setItems() {
	cfg := m.com.Config()
	if cfg == nil {
		return
	}

	states := m.com.Workspace.MCPGetStates()
	items := []list.FilterableItem{}

	for _, mcpCfg := range cfg.MCP.Sorted() {
		name := mcpCfg.Name
		serverType := string(mcpCfg.MCP.Type)
		
		// Get state if available
		var state mcp.State
		var err error
		var toolCount, promptCount int
		if info, ok := states[name]; ok {
			state = info.State
			err = info.Error
			toolCount = info.Counts.Tools
			promptCount = info.Counts.Prompts
		} else {
			state = mcp.StateDisabled
		}

		item := &MCPServerItem{
			Versioned:   list.NewVersioned(),
			Name:        name,
			ServerType:  serverType,
			State:       state,
			Error:       err,
			ToolCount:   toolCount,
			PromptCount: promptCount,
			Disabled:    mcpCfg.MCP.Disabled,
			t:           m.com.Styles,
		}
		items = append(items, item)
	}

	m.list.SetItems(items...)
	if len(items) > 0 {
		m.list.SetSelected(0)
		m.list.ScrollToTop()
	}
}

// Filter implements list.FilterableItem.
func (i *MCPServerItem) Filter() string {
	return i.Name + " " + i.ServerType
}

// ID implements list.FilterableItem.
func (i *MCPServerItem) ID() string {
	return i.Name
}

// Finished implements list.Item.
func (i *MCPServerItem) Finished() bool {
	return true
}

// SetFocused implements list.FilterableItem.
func (i *MCPServerItem) SetFocused(focused bool) {
	if i.focused != focused {
		i.focused = focused
		i.Bump()
	}
}

// SetMatch implements list.FilterableItem.
func (i *MCPServerItem) SetMatch(_ interface{}) {
	// Not implementing fuzzy match for now
}

// Render implements list.Item.
func (i *MCPServerItem) Render(width int) string {
	t := i.t
	
	var icon string
	var statusText string
	
	switch i.State {
	case mcp.StateConnected:
		icon = t.Resource.OnlineIcon.String()
		statusText = fmt.Sprintf("%d tools, %d prompts", i.ToolCount, i.PromptCount)
	case mcp.StateError:
		icon = t.Resource.ErrorIcon.String()
		if i.Error != nil {
			statusText = "error: " + i.Error.Error()
		} else {
			statusText = "error"
		}
	case mcp.StateStarting:
		icon = t.Resource.BusyIcon.String()
		statusText = "starting..."
	case mcp.StateDisabled:
		icon = t.Resource.DisabledIcon.String()
		statusText = "disabled"
	default:
		icon = t.Resource.OfflineIcon.String()
		statusText = "unknown"
	}

	nameStyle := t.Resource.Name

	cursor := "  "
	if i.focused {
		cursor = "> "
		nameStyle = t.Dialog.SelectedItem
	}

	line := fmt.Sprintf("%s%s %s", cursor, icon, nameStyle.Render(i.Name))

	// Add type and status
	typeInfo := t.Resource.AdditionalText.Render(fmt.Sprintf("[%s]", i.ServerType))
	statusInfo := t.Resource.StatusText.Render(statusText)

	line = fmt.Sprintf("%s  %s  %s", line, typeInfo, statusInfo)

	return line
}