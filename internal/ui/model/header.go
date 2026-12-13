package model

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/hackafterdark/phosphor/internal/fsext"
	"github.com/hackafterdark/phosphor/internal/ui/common"
	"github.com/hackafterdark/phosphor/internal/ui/styles"
	"github.com/hackafterdark/phosphor/internal/version"
	"github.com/hackafterdark/phosphor/pkg/config"
	"github.com/hackafterdark/phosphor/pkg/goal"
	"github.com/hackafterdark/phosphor/pkg/session"
)

const (
	headerDiag           = "╱"
	minHeaderDiags       = 3
	leftPadding          = 1
	rightPadding         = 1
	diagToDetailsSpacing = 1 // space between diagonal pattern and details section
)

type header struct {
	// cached logo and compact logo
	logo        string
	compactLogo string

	com     *common.Common
	width   int
	compact bool

	// latestVersion is the newest release version discovered by the startup
	// update check. Empty when no update is known. Rendered under the current
	// version on the welcome screen so users can glance at both.
	latestVersion string
}

// newHeader creates a new header model.
func newHeader(com *common.Common) *header {
	h := &header{
		com: com,
	}
	h.refresh()
	return h
}

// refresh rebuilds cached logo strings using the current styles. Call
// after the theme changes.
func (h *header) refresh() {
	t := h.com.Styles
	h.compactLogo = styles.ApplyForegroundGrad(t.Header.LogoGradCanvas, t.LogoConfig.AppTitle, t.Header.LogoGradFromColor, t.Header.LogoGradToColor)
	// Force drawHeader to re-render the wide logo on the next frame.
	h.width = 0
	h.logo = ""
}

// drawHeader draws the header for the given session.
func (h *header) drawHeader(
	scr uv.Screen,
	area uv.Rectangle,
	session *session.Session,
	compact bool,
	detailsOpen bool,
	width int,
	hyperCredits *int,
	currentGoal *goal.Goal,
) {
	t := h.com.Styles
	if width != h.width || compact != h.compact {
		h.logo = renderLogo(h.com.Styles, t.LogoConfig.AppTitle, t.LogoConfig.FigletFont, t.LogoConfig.FigletSolid, compact, false, width)
	}

	h.width = width
	h.compact = compact

	if !compact || session == nil {
		logoLines := strings.Split(h.logo, "\n")
		logoWidth := 0
		if len(logoLines) > 0 {
			logoWidth = lipgloss.Width(logoLines[0])
		}

		leftPadLogo := max(0, (width-logoWidth)/2)
		padLogo := strings.Repeat(" ", leftPadLogo)
		for i, line := range logoLines {
			logoLines[i] = padLogo + line
		}
		centeredLogo := strings.Join(logoLines, "\n")

		versionStr := version.Version
		if !strings.HasPrefix(versionStr, "v") {
			versionStr = "v" + versionStr
		}
		versionWidth := lipgloss.Width(versionStr)
		leftPadVersion := max(0, (width-versionWidth)/2)
		versionStyled := strings.Repeat(" ", leftPadVersion) + lipgloss.NewStyle().Foreground(t.Logo.VersionColor).Render(versionStr)

		fullHeader := centeredLogo + "\n\n" + versionStyled

		// When the startup check found a newer release, show it under the
		// current version so users can glance at both at once.
		if h.latestVersion != "" {
			latest := h.latestVersion
			if !strings.HasPrefix(latest, "v") {
				latest = "v" + latest
			}
			hint := fmt.Sprintf("update available: %s", latest)
			hintWidth := lipgloss.Width(hint)
			leftPadHint := max(0, (width-hintWidth)/2)
			hintStyled := strings.Repeat(" ", leftPadHint) + lipgloss.NewStyle().Foreground(t.Logo.VersionColor).Render(hint)
			fullHeader += "\n" + hintStyled
		}

		uv.NewStyledString(fullHeader).Draw(scr, area)
		return
	}

	if session.ID == "" {
		return
	}

	var b strings.Builder
	b.WriteString(h.compactLogo)
	b.WriteString(" ")

	availDetailWidth := width - leftPadding - rightPadding - lipgloss.Width(b.String()) - minHeaderDiags - diagToDetailsSpacing
	lspErrorCount := 0
	for _, info := range h.com.Workspace.LSPGetStates() {
		lspErrorCount += info.DiagnosticCount
	}
	details := renderHeaderDetails(
		h.com,
		session,
		lspErrorCount,
		detailsOpen,
		availDetailWidth,
		hyperCredits,
		currentGoal,
	)

	remainingWidth := width -
		lipgloss.Width(b.String()) -
		lipgloss.Width(details) -
		leftPadding -
		rightPadding -
		diagToDetailsSpacing

	if remainingWidth > 0 {
		b.WriteString(t.Header.Diagonals.Render(
			strings.Repeat(headerDiag, max(minHeaderDiags, remainingWidth)),
		))
		b.WriteString(" ")
	}

	b.WriteString(details)

	view := uv.NewStyledString(
		t.Header.Wrapper.Padding(0, rightPadding, 0, leftPadding).Render(b.String()),
	)
	view.Draw(scr, area)
}

// renderHeaderDetails renders the details section of the header.
func renderHeaderDetails(
	com *common.Common,
	session *session.Session,
	lspErrorCount int,
	detailsOpen bool,
	availWidth int,
	hyperCredits *int,
	currentGoal *goal.Goal,
) string {
	t := com.Styles

	var parts []string

	if lspErrorCount > 0 {
		parts = append(parts, t.LSP.ErrorDiagnostic.Render(fmt.Sprintf("%s%d", styles.LSPErrorIcon, lspErrorCount)))
	}

	agentCfg := com.Config().Agents[config.AgentSystem]
	model := com.Config().GetModelByType(agentCfg.Model)
	if model != nil && model.ContextWindow > 0 {
		tokens := session.CurrentTokens
		if tokens == 0 {
			tokens = session.PromptTokens + session.CompletionTokens
		}
		percentage := (float64(tokens) / float64(model.ContextWindow)) * 100
		percentageText := fmt.Sprintf("%d%%", int(percentage))
		if session.EstimatedUsage {
			percentageText = "~" + percentageText
		}
		formattedPercentage := t.Header.Percentage.Render(percentageText)
		parts = append(parts, formattedPercentage)
	}

	const keystroke = "ctrl+d"
	if detailsOpen {
		parts = append(parts, t.Header.Keystroke.Render(keystroke)+t.Header.KeystrokeTip.Render(" close"))
	} else {
		parts = append(parts, t.Header.Keystroke.Render(keystroke)+t.Header.KeystrokeTip.Render(" open "))
	}

	if currentGoal != nil {
		status := string(currentGoal.Status)
		goalPart := t.Header.Percentage.Render("Goal: ") + t.Header.WorkingDir.Render(currentGoal.Objective) + t.Header.Percentage.Render(fmt.Sprintf(" (%s)", status))
		parts = append(parts, goalPart)
	}

	dot := t.Header.Separator.Render(" • ")
	metadata := strings.Join(parts, dot)
	metadata = dot + metadata

	const dirTrimLimit = 4
	cwd := fsext.DirTrim(fsext.PrettyPath(com.Workspace.WorkingDir()), dirTrimLimit)
	cwd = t.Header.WorkingDir.Render(cwd)

	result := cwd + metadata
	return ansi.Truncate(result, max(0, availWidth), "…")
}
