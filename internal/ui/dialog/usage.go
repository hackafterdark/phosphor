package dialog

import (
	"context"
	"database/sql"
	"fmt"
	"image/color"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/NimbleMarkets/ntcharts/barchart"
	"github.com/NimbleMarkets/ntcharts/canvas"
	"github.com/NimbleMarkets/ntcharts/canvas/runes"
	v1lipgloss "github.com/charmbracelet/lipgloss"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/hackafterdark/phosphor/internal/ui/common"
	"github.com/hackafterdark/phosphor/internal/ui/styles"
	"github.com/hackafterdark/phosphor/pkg/db"
)

// UsageID is the identifier for the usage stats dialog.
const UsageID = "usage"

// usagePanel identifies which panel the usage dialog shows.
type usagePanel int

const (
	usagePanelTokens usagePanel = iota
	usagePanelTools
)

// LoadUsageDataMsg is an internal message that triggers data loading.
type LoadUsageDataMsg struct{}

// toolUsageResultMsg carries tool/command usage counts for one time
// range. It is produced asynchronously by a tea.Cmd so the heavy
// message-table scans never run inside message handling.
type toolUsageResultMsg struct {
	tools        []db.GetToolUsageRangeRow
	programs     [][2]string
	selectedTime TimeRange
}

// TimeRange represents a selectable time range for usage stats.
type TimeRange int

const (
	TimeRange1Day TimeRange = iota
	TimeRange7Days
	TimeRange30Days
	TimeRange60Days
	TimeRange90Days
)

func (tr TimeRange) String() string {
	switch tr {
	case TimeRange1Day:
		return "1D"
	case TimeRange7Days:
		return "7D"
	case TimeRange30Days:
		return "30D"
	case TimeRange60Days:
		return "60D"
	case TimeRange90Days:
		return "90D"
	default:
		return "30D"
	}
}

func (tr TimeRange) days() int {
	switch tr {
	case TimeRange1Day:
		return 1
	case TimeRange7Days:
		return 7
	case TimeRange30Days:
		return 30
	case TimeRange60Days:
		return 60
	case TimeRange90Days:
		return 90
	default:
		return 30
	}
}

// UsageStats represents a single day of usage data.
type UsageStats struct {
	Day              string
	DaysAgo          int
	PromptTokens     int64
	CompletionTokens int64
	ReasoningTokens  int64
}

// Usage represents the usage stats dialog.
type Usage struct {
	com               *common.Common
	selectedTimeRange TimeRange
	usageData         []UsageStats
	chart             barchart.Model
	chartReady        bool
	chartError        error
	windowWidth       int
	windowHeight      int
	dialogWidth       int
	dialogHeight      int
	dateRange         string
	panel             usagePanel
	toolUsage         []db.GetToolUsageRangeRow
	programUsage      [][2]string

	styles *styles.Styles
}

// usageDialogMaxWidth is the maximum width for the usage stats dialog.
const usageDialogMaxWidth = 100

// usageDialogMaxHeight is the maximum height for the usage stats dialog.
const usageDialogMaxHeight = 40

var _ Dialog = (*Usage)(nil)

// NewUsage creates a new usage stats dialog.
func NewUsage(com *common.Common) *Usage {
	return &Usage{
		com:               com,
		selectedTimeRange: TimeRange30Days,
		styles:            com.Styles,
	}
}

// ID implements Dialog.
func (u *Usage) ID() string {
	return UsageID
}

// HandleMsg implements [Dialog].
func (u *Usage) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		u.windowWidth = msg.Width
		u.windowHeight = msg.Height
		return nil
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, CloseKey):
			return ActionClose{}
		case key.Matches(msg, key.NewBinding(key.WithKeys("left"))),
			key.Matches(msg, key.NewBinding(key.WithKeys("shift+tab"))):
			return u.prevTimeRange()
		case key.Matches(msg, key.NewBinding(key.WithKeys("right"))),
			key.Matches(msg, key.NewBinding(key.WithKeys("tab"))):
			return u.nextTimeRange()
		case key.Matches(msg, key.NewBinding(key.WithKeys("t"))):
			if u.panel == usagePanelTokens {
				u.panel = usagePanelTools
			} else {
				u.panel = usagePanelTokens
			}
		}
	case LoadUsageDataMsg:
		u.loadUsageData()
		return u.loadToolUsageCmd()
	case toolUsageResultMsg:
		// Ignore results for a range the user has since left behind.
		if msg.selectedTime == u.selectedTimeRange {
			u.toolUsage = msg.tools
			u.programUsage = msg.programs
		}
	}
	return nil
}

// Draw implements Dialog.
func (u *Usage) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	t := u.styles
	u.dialogWidth = max(0, min(usageDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	u.dialogHeight = max(0, min(usageDialogMaxHeight, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))

	rc := NewRenderContext(t, u.dialogWidth)
	rc.Title = "Usage Stats"

	if !u.chartReady {
		if u.chartError != nil {
			rc.AddPart(lipgloss.NewStyle().Foreground(lipgloss.Color("9")).Render("Error: " + u.chartError.Error()))
		} else {
			rc.AddPart(t.Dialog.InputPrompt.Render("Loading usage data..."))
		}
		DrawCenter(scr, area, rc.Render())
		return nil
	}

	if u.panel == usagePanelTools {
		u.drawToolsPanel(rc)
		DrawCenter(scr, area, rc.Render())
		return nil
	}

	// Spacing above the time range selector
	rc.AddPart(" ")

	// Time range selector
	rc.AddPart(u.drawTimeRangeText())

	// Spacing below the time range selector (above date range)
	rc.AddPart(" ")

	// Date range header
	if u.dateRange != "" {
		rc.AddPart(lipgloss.NewStyle().
			Foreground(lipgloss.Color("240")).
			Render("  " + u.dateRange))
	}

	// Spacing below date range (above legend)
	rc.AddPart(" ")

	// Legend
	inColor := u.themeColor(u.styles.WorkingGradFromColor)
	outColor := u.themeColor(u.styles.WorkingGradToColor)
	reasonColor := u.reasonSeriesColor()
	rc.AddPart("  Tokens In      " + v1lipgloss.NewStyle().Foreground(inColor).Render("\u2588"))
	rc.AddPart("  Tokens Out     " + v1lipgloss.NewStyle().Foreground(outColor).Render("\u2588"))
	rc.AddPart("  Tokens Think   " + v1lipgloss.NewStyle().Foreground(reasonColor).Render("\u2588"))

	// Spacing below legend (above chart)
	rc.AddPart(" ")

	// Chart
	chartLines := strings.Split(u.chart.View(), "\n")
	for i, line := range chartLines {
		chartLines[i] = "  " + line
	}
	rc.AddPart(strings.Join(chartLines, "\n"))

	// X-axis subtitle (centered and directly below chart)
	dialogStyle := u.styles.Dialog.View
	usableWidth := u.dialogWidth - dialogStyle.GetHorizontalFrameSize()
	graphWidth := usableWidth - 4
	if graphWidth < 10 {
		graphWidth = 10
	}
	rc.AddPart("  " + lipgloss.NewStyle().
		Foreground(lipgloss.Color("240")).
		Width(graphWidth).
		Align(lipgloss.Center).
		Render("days ago"))

	// Spacing below x-axis subtitle (above totals summary)
	rc.AddPart(" ")

	// Total tokens summary
	var totalPrompt, totalCompletion, totalReasoning int64
	for _, d := range u.usageData {
		totalPrompt += d.PromptTokens
		totalCompletion += d.CompletionTokens
		totalReasoning += d.ReasoningTokens
	}
	total := totalPrompt + totalCompletion

	rc.AddPart(fmt.Sprintf("  Total: %s tokens", formatTokenCount(total)))
	rc.AddPart("  In: " + formatTokenCount(totalPrompt) +
		"  Out: " + formatTokenCount(totalCompletion) +
		"  Think: " + formatTokenCount(totalReasoning))

	// Spacing below totals summary (above help line)
	rc.AddPart(" ")

	// Help line
	rc.AddPart(lipgloss.NewStyle().
		Foreground(lipgloss.Color("240")).
		Render("  ←/→/Tab: cycle time range  •  t: tools  •  Esc: close"))

	DrawCenter(scr, area, rc.Render())
	return nil
}

// maxToolUsageRows is the per-list cap when the dialog has room.
const maxToolUsageRows = 10

// toolUsageRowBudget returns how many content rows each list may show
// after reserving the title, time-range selector, headings, footer,
// help line, and dialog frame.
func (u *Usage) toolUsageRowBudget() int {
	// 2 spacer lines, the time-range selector, 2 headings, the footer
	// hint, and the help line.
	const fixedRows = 8
	frame := u.styles.Dialog.View.GetVerticalFrameSize()
	budget := u.dialogHeight - frame - fixedRows
	if budget < 0 {
		return 0
	}
	return min(maxToolUsageRows, budget)
}

// drawToolsPanel renders the tool/command usage panel: which tools were
// called and which programs ran through bash in the selected range.
func (u *Usage) drawToolsPanel(rc *RenderContext) {
	rc.AddPart(" ")
	rc.AddPart(u.drawTimeRangeText())
	rc.AddPart(" ")

	budget := u.toolUsageRowBudget()
	muted := lipgloss.NewStyle().Foreground(lipgloss.Color("240"))
	rc.AddPart(muted.Render("  Top tools called"))
	if len(u.toolUsage) == 0 {
		rc.AddPart("  (none)")
	}
	for _, row := range u.toolUsage[:min(budget, len(u.toolUsage))] {
		name, _ := row.ToolName.(string)
		rc.AddPart(fmt.Sprintf("  %-20s %d", name, row.CallCount))
	}

	rc.AddPart(" ")
	rc.AddPart(muted.Render("  Top programs run via bash"))
	if len(u.programUsage) == 0 {
		rc.AddPart("  (none)")
	}
	for _, row := range u.programUsage[:min(budget, len(u.programUsage))] {
		rc.AddPart(fmt.Sprintf("  %-20s %s", row[0], row[1]))
	}

	rc.AddPart(" ")
	rc.AddPart(muted.Render(
		"  Repeatedly-prompted tools/commands can be allow-listed in phosphor.json under permissions.allowed_tools / permissions.allow_commands"))
	rc.AddPart(lipgloss.NewStyle().
		Foreground(lipgloss.Color("240")).
		Render("  t: tokens  •  Esc: close"))
}

func (u *Usage) drawTimeRangeText() string {
	var ranges []string
	for _, tr := range []TimeRange{TimeRange1Day, TimeRange7Days, TimeRange30Days, TimeRange60Days, TimeRange90Days} {
		if tr == u.selectedTimeRange {
			ranges = append(ranges, lipgloss.NewStyle().
				Background(u.styles.Dialog.InputPrompt.GetBackground()).
				Foreground(u.styles.Dialog.InputPrompt.GetForeground()).
				Bold(true).
				Render(" "+tr.String()+" "))
		} else {
			ranges = append(ranges, lipgloss.NewStyle().
				Foreground(lipgloss.Color("240")).
				Render(" "+tr.String()+" "))
		}
	}
	return "  " + strings.Join(ranges, "  ")
}

// GetUsageStats returns the current usage data.
func (u *Usage) GetUsageStats() []UsageStats {
	return slices.Clone(u.usageData)
}

// GetSelectedTimeRange returns the currently selected time range.
func (u *Usage) GetSelectedTimeRange() TimeRange {
	return u.selectedTimeRange
}

func (u *Usage) nextTimeRange() tea.Cmd {
	u.selectedTimeRange = (u.selectedTimeRange + 1) % 5
	u.loadUsageData()
	return u.loadToolUsageCmd()
}

func (u *Usage) prevTimeRange() tea.Cmd {
	u.selectedTimeRange = (u.selectedTimeRange - 1 + 5) % 5
	u.loadUsageData()
	return u.loadToolUsageCmd()
}

func (u *Usage) loadUsageData() {
	if u.com.DB() == nil {
		u.chartReady = false
		u.chartError = fmt.Errorf("database not available")
		return
	}

	q := db.New(u.com.DB())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	daysStr := "-" + strconv.Itoa(u.selectedTimeRange.days()) + " days"
	rows, err := q.GetUsageByDayRange(ctx, sql.NullString{String: daysStr, Valid: true})
	if err != nil {
		u.chartReady = false
		u.chartError = fmt.Errorf("failed to fetch usage data: %w", err)
		return
	}

	u.usageData = make([]UsageStats, 0, len(rows))
	for _, row := range rows {
		day, _ := row.Day.(string)
		promptTokens := int64(0)
		completionTokens := int64(0)
		reasoningTokens := int64(0)
		if row.PromptTokens.Valid {
			promptTokens = int64(row.PromptTokens.Float64)
		}
		if row.CompletionTokens.Valid {
			completionTokens = int64(row.CompletionTokens.Float64)
		}
		if row.ReasoningTokens.Valid {
			reasoningTokens = int64(row.ReasoningTokens.Float64)
		}
		u.usageData = append(u.usageData, UsageStats{
			Day:              day,
			PromptTokens:     promptTokens,
			CompletionTokens: completionTokens,
			ReasoningTokens:  reasoningTokens,
		})
	}

	// Fill in missing days with zero values so the chart shows the full time range.
	u.usageData = u.fillMissingDays()

	// Set date range header.
	u.setDateRange()

	// Aggregate into weekly buckets for 30D+ ranges.
	u.usageData = u.aggregateWeekly()

	u.buildChart()
	u.chartReady = true
	u.chartError = nil
}

// loadToolUsageCmd loads per-tool call counts and the top programs used
// in bash commands for the selected time range as a tea.Cmd. The panel
// stays empty until the result message lands; failures leave it empty
// rather than blocking the token chart.
func (u *Usage) loadToolUsageCmd() tea.Cmd {
	if u.com.DB() == nil {
		u.toolUsage = nil
		u.programUsage = nil
		return nil
	}
	selected := u.selectedTimeRange
	daysStr := "-" + strconv.Itoa(selected.days()) + " days"
	return func() tea.Msg {
		q := db.New(u.com.DB())
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		tools, err := q.GetToolUsageRange(ctx, sql.NullString{String: daysStr, Valid: true})
		if err != nil {
			return toolUsageResultMsg{selectedTime: selected}
		}
		cmds, err := q.GetBashCommandsRange(ctx, sql.NullString{String: daysStr, Valid: true})
		if err != nil {
			return toolUsageResultMsg{tools: tools, selectedTime: selected}
		}
		counts := map[string]int64{}
		for _, row := range cmds {
			cmd, _ := row.Command.(string)
			for _, program := range extractPrograms(cmd) {
				counts[program]++
			}
		}
		var programUsage [][2]string
		for program, count := range counts {
			programUsage = append(programUsage, [2]string{program, strconv.FormatInt(count, 10)})
		}
		slices.SortFunc(programUsage, func(a, b [2]string) int {
			ac, _ := strconv.ParseInt(a[1], 10, 64)
			bc, _ := strconv.ParseInt(b[1], 10, 64)
			return int(bc - ac)
		})
		return toolUsageResultMsg{tools: tools, programs: programUsage, selectedTime: selected}
	}
}

// extractPrograms returns the program names invoked by a shell command:
// the base names of every segment's real command word, skipping shell
// builtins and looking through delegating wrappers (sudo, time, ...) so
// `sudo go test` still counts `go`. It is advisory display data, so
// parsing is deliberately best-effort.
func extractPrograms(command string) []string {
	var programs []string
	for _, segment := range splitShellSegments(command) {
		fields := strings.Fields(segment)
		for len(fields) > 0 {
			word := fields[0]
			if isWrapperProgram(word) {
				// Look through the wrapper: drop it and any options
				// and inspect the delegated program instead.
				fields = fields[1:]
				for len(fields) > 0 && strings.HasPrefix(fields[0], "-") {
					fields = fields[1:]
				}
				continue
			}
			if skipProgram(word) {
				break
			}
			if i := strings.LastIndexByte(word, '/'); i >= 0 {
				word = word[i+1:]
			}
			programs = append(programs, word)
			break
		}
	}
	return programs
}

var skipPrograms = []string{"cd", "export", "source", ".", "eval", "exec", "do", "then", "else", "fi", "done"}

// wrapperPrograms delegate to another program rather than running
// themselves; the delegated program is the one worth counting.
var wrapperPrograms = []string{"sudo", "time"}

func skipProgram(word string) bool {
	return slices.Contains(skipPrograms, word)
}

func isWrapperProgram(word string) bool {
	return slices.Contains(wrapperPrograms, word)
}

// splitShellSegments splits a command on the common control operators.
func splitShellSegments(command string) []string {
	return strings.FieldsFunc(command, func(r rune) bool {
		return r == 0x26 || r == 0x7c || r == 0x3b || r == 0x0a // & | ; \n
	})
}

func (u *Usage) themeColor(c color.Color) v1lipgloss.Color {
	if c == nil {
		return v1lipgloss.Color("")
	}
	r, g, b, _ := c.RGBA()
	return v1lipgloss.Color(fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8))
}

// reasonSeriesColor returns the color for the reasoning token series.
// It follows the theme via the info accent so it stays consistent across
// themes, falling back to a neutral ANSI code when unset.
func (u *Usage) reasonSeriesColor() v1lipgloss.Color {
	if fg := u.styles.LSP.InfoDiagnostic.GetForeground(); fg != nil {
		return u.themeColor(fg)
	}
	return v1lipgloss.Color("33")
}

func (u *Usage) buildChart() {
	if len(u.usageData) == 0 {
		return
	}

	// Determine chart dimensions based on constrained dialog size.
	// Reserve space for title, time range selector, date range, legend,
	// summary, and help lines. Leave margins around the chart.
	dialogStyle := u.styles.Dialog.View
	usableWidth := u.dialogWidth - dialogStyle.GetHorizontalFrameSize()
	graphWidth := usableWidth - 4
	if graphWidth < 10 {
		graphWidth = 10
	}

	usableHeight := u.dialogHeight - dialogStyle.GetVerticalFrameSize()
	// Reserve 16 lines for title, selector, header, legend, spacers, help, etc.
	graphHeight := usableHeight - 16
	if graphHeight < 6 {
		graphHeight = 6
	}

	// Limit the number of bars to fit the chart width
	data := u.usageData
	maxBars := graphWidth / 2
	if len(data) > maxBars {
		data = data[len(data)-maxBars:]
	}

	ch := barchart.New(graphWidth, graphHeight)
	ch.AutoMaxValue = true
	ch.AutoBarWidth = true
	ch.SetShowAxis(true)
	ch.AxisStyle = v1lipgloss.NewStyle().Foreground(v1lipgloss.Color("15"))
	ch.LabelStyle = v1lipgloss.NewStyle().Foreground(v1lipgloss.Color("15"))

	inColor := u.themeColor(u.styles.WorkingGradFromColor)
	outColor := u.themeColor(u.styles.WorkingGradToColor)
	reasonColor := u.reasonSeriesColor()

	for _, d := range data {
		bar := barchart.BarData{
			Label: strconv.Itoa(d.DaysAgo),
			Values: []barchart.BarValue{
				{
					Name:  "Tokens In",
					Value: float64(d.PromptTokens),
					Style: v1lipgloss.NewStyle().Foreground(inColor),
				},
				{
					Name:  "Tokens Out",
					Value: float64(d.CompletionTokens),
					Style: v1lipgloss.NewStyle().Foreground(outColor),
				},
				{
					Name:  "Tokens Think",
					Value: float64(d.ReasoningTokens),
					Style: v1lipgloss.NewStyle().Foreground(reasonColor),
				},
			},
		}
		ch.Push(bar)
	}

	ch.Draw()
	u.chart = ch
	u.postProcessChart()
}

func (u *Usage) postProcessChart() {
	if u.chart.Height() < 3 {
		return
	}
	originY := u.chart.Height() - 2
	canvasModel := &u.chart.Canvas
	sf := u.chart.Scale()

	inColor := u.themeColor(u.styles.WorkingGradFromColor)
	outColor := u.themeColor(u.styles.WorkingGradToColor)
	reasonColor := u.reasonSeriesColor()

	// Scan the canvas columns from left to right.
	for x := 0; x < canvasModel.Width(); x++ {
		// Get BarData to determine if a bar is drawn in this column.
		barData := u.chart.BarDataFromPoint(canvas.Point{X: x, Y: originY - 1})
		if barData.Label == "" {
			continue
		}

		daysAgo, err := strconv.Atoi(barData.Label)
		if err != nil {
			continue
		}

		// Find the matching UsageStats in u.usageData.
		var d UsageStats
		found := false
		for _, stat := range u.usageData {
			if stat.DaysAgo == daysAgo {
				d = stat
				found = true
				break
			}
		}
		if !found {
			// Also support weekly aggregated view if u.usageData has it.
			// In weekly mode, d.DaysAgo matches the first day of that week.
			// Let's search if daysAgo belongs to the week starting at stat.DaysAgo.
			// Since we grouped by daysAgo / 7 in aggregateWeekly:
			for _, stat := range u.usageData {
				if stat.DaysAgo/7 == daysAgo/7 {
					d = stat
					found = true
					break
				}
			}
		}
		if !found {
			continue
		}

		hIn := float64(d.PromptTokens) * sf
		hOut := float64(d.PromptTokens+d.CompletionTokens) * sf
		hReason := float64(d.PromptTokens+d.CompletionTokens+d.ReasoningTokens) * sf

		// Tiny series (e.g. reasoning vs. 100k-token prompts) would round
		// down to zero cells, so give every nonzero segment at least one
		// visible cell, keeping the stacked order intact.
		if d.PromptTokens > 0 && hIn < 1 {
			hIn = 1
		}
		if hOut < hIn {
			hOut = hIn
		}
		if d.CompletionTokens > 0 && hOut < hIn+1 {
			hOut = hIn + 1
		}
		if hReason < hOut {
			hReason = hOut
		}
		if d.ReasoningTokens > 0 && hReason < hOut+1 {
			hReason = hOut + 1
		}
		if maxH := float64(originY - 1); hReason > maxH {
			hReason = maxH
			if hOut > hReason {
				hOut = hReason
			}
			if hIn > hOut {
				hIn = hOut
			}
		}

		segs := []struct {
			end float64
			col v1lipgloss.Color
		}{
			{end: hIn, col: inColor},
			{end: hOut, col: outColor},
			{end: hReason, col: reasonColor},
		}

		// segIdxAt returns the index of the stacked segment covering height h,
		// or -1 when h is at or above the top of the bar.
		segIdxAt := func(h float64) int {
			for i, seg := range segs {
				if h < seg.end {
					return i
				}
			}
			return -1
		}

		// Re-draw the column using our custom logic that handles stacked backgrounds.
		for i := 0; i < originY; i++ {
			y := originY - 1 - i
			low := float64(i)
			high := float64(i + 1)

			lowIdx := segIdxAt(low)
			if lowIdx < 0 {
				canvasModel.SetCell(canvas.Point{X: x, Y: y}, canvas.NewCell(0))
				continue
			}

			// Find the first segment boundary that crosses this cell.
			boundary := -1.0
			for _, cand := range []float64{hIn, hOut, hReason} {
				if cand > low && cand < high {
					boundary = cand
					break
				}
			}

			if boundary < 0 {
				canvasModel.SetCell(canvas.Point{X: x, Y: y},
					canvas.NewCellWithStyle(runes.FullBlock,
						v1lipgloss.NewStyle().Foreground(segs[lowIdx].col)))
				continue
			}

			r := runes.LowerBlockElementFromFloat64(boundary - low)
			style := v1lipgloss.NewStyle().Foreground(segs[lowIdx].col)
			if highIdx := segIdxAt(boundary); highIdx >= 0 {
				style = style.Background(segs[highIdx].col)
			}
			canvasModel.SetCell(canvas.Point{X: x, Y: y}, canvas.NewCellWithStyle(r, style))
		}
	}
}

// fillMissingDays adds zero-value entries for any days in the selected range
// that have no data, so the chart shows the full time span.
func (u *Usage) fillMissingDays() []UsageStats {
	days := u.selectedTimeRange.days()
	now := time.Now()

	// Build a set of existing days from the query result.
	existing := make(map[string]bool, len(u.usageData))
	for _, d := range u.usageData {
		existing[d.Day] = true
	}

	// Generate all days in the range (oldest first).
	result := make([]UsageStats, 0, days)
	for i := days - 1; i >= 0; i-- {
		day := now.AddDate(0, 0, -i)
		dayStr := day.Format("2006-01-02")
		if existing[dayStr] {
			// Find the matching data entry.
			for _, d := range u.usageData {
				if d.Day == dayStr {
					d.DaysAgo = i
					result = append(result, d)
					break
				}
			}
		} else {
			result = append(result, UsageStats{Day: dayStr, DaysAgo: i})
		}
	}
	return result
}

// setDateRange sets the date range header string.
func (u *Usage) setDateRange() {
	days := u.selectedTimeRange.days()
	now := time.Now()
	endDate := now.Format("Jan 2")
	startDate := now.AddDate(0, 0, -(days - 1)).Format("Jan 2")
	u.dateRange = fmt.Sprintf("%s – %s", startDate, endDate)
}

// aggregateWeekly groups daily data into weekly buckets for 30D+ ranges.
func (u *Usage) aggregateWeekly() []UsageStats {
	days := u.selectedTimeRange.days()
	if days <= 7 {
		// Return a copy to avoid shared backing array issues with slices.Reverse.
		result := make([]UsageStats, len(u.usageData))
		copy(result, u.usageData)
		return result
	}

	// Group by week (7-day periods).
	weeks := make(map[int]*UsageStats)
	var weekKeys []int

	for _, d := range u.usageData {
		weekNum := d.DaysAgo / 7
		if _, ok := weeks[weekNum]; !ok {
			weeks[weekNum] = &UsageStats{
				Day:     d.Day,
				DaysAgo: d.DaysAgo,
			}
			weekKeys = append(weekKeys, weekNum)
		}
		weeks[weekNum].PromptTokens += d.PromptTokens
		weeks[weekNum].CompletionTokens += d.CompletionTokens
		weeks[weekNum].ReasoningTokens += d.ReasoningTokens
	}

	// Sort by week number and build result in descending order (oldest week first).
	slices.Sort(weekKeys)
	slices.Reverse(weekKeys)
	result := make([]UsageStats, 0, len(weekKeys))
	for _, wk := range weekKeys {
		result = append(result, *weeks[wk])
	}
	return result
}

func formatTokenCount(n int64) string {
	if n >= 1_000_000_000 {
		return strconv.FormatInt(n/1_000_000_000, 10) + "B"
	}
	if n >= 1_000_000 {
		return strconv.FormatInt(n/1_000_000, 10) + "M"
	}
	if n >= 1_000 {
		return strconv.FormatInt(n/1_000, 10) + "K"
	}
	return strconv.FormatInt(n, 10)
}
