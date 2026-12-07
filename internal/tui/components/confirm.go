package components

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
)

// ConfirmModal displays a confirmation dialog with Confirm / Cancel buttons.
type ConfirmModal struct {
	ID           string
	Title        string
	Message      string
	Danger       bool
	ConfirmLabel string
	CancelLabel  string
	FocusConfirm bool
	Payload      any
}

// ConfirmResult indicates the outcome of handling a key in ConfirmModal.
type ConfirmResult int

const (
	ConfirmPending ConfirmResult = iota
	ConfirmAccepted
	ConfirmCanceled
)

// NewConfirmModal builds a confirmation dialog.
func NewConfirmModal(id, title, message string, danger bool, payload any) *ConfirmModal {
	return &ConfirmModal{
		ID:           id,
		Title:        title,
		Message:      message,
		Danger:       danger,
		ConfirmLabel: "Confirm (y)",
		CancelLabel:  "Cancel (n)",
		FocusConfirm: !danger, // safe default for destructive operations
		Payload:      payload,
	}
}

// Update handles keyboard input for the confirmation dialog.
func (c *ConfirmModal) Update(msg tea.KeyMsg) ConfirmResult {
	switch msg.String() {
	case "y", "Y":
		return ConfirmAccepted
	case "n", "N", "esc", "ctrl+c":
		return ConfirmCanceled
	case "left", "right", "tab", "shift+tab", "h", "l":
		c.FocusConfirm = !c.FocusConfirm
	case "enter", " ":
		if c.FocusConfirm {
			return ConfirmAccepted
		}
		return ConfirmCanceled
	}
	return ConfirmPending
}

// View renders the confirmation dialog box.
func (c *ConfirmModal) View(maxWidth int) string {
	boxW := 62
	if maxWidth > 0 && maxWidth-6 < boxW {
		boxW = maxWidth - 6
	}
	if boxW < 34 {
		boxW = 34
	}

	accent := lipgloss.Color("#22D3EE")
	if c.Danger {
		accent = lipgloss.Color("#F87171")
	}

	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(accent)
	bodyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0")).Width(boxW - 6)

	activeBtn := lipgloss.NewStyle().
		Bold(true).
		Foreground(lipgloss.Color("#0F172A")).
		Background(accent).
		Padding(0, 2)
	idleBtn := lipgloss.NewStyle().
		Foreground(lipgloss.Color("#CBD5E1")).
		Background(lipgloss.Color("#1E293B")).
		Padding(0, 2)

	var confirmBtn, cancelBtn string
	if c.FocusConfirm {
		confirmBtn = activeBtn.Render(c.ConfirmLabel)
		cancelBtn = idleBtn.Render(c.CancelLabel)
	} else {
		confirmBtn = idleBtn.Render(c.ConfirmLabel)
		cancelBtn = activeBtn.Render(c.CancelLabel)
	}

	content := strings.Join([]string{
		titleStyle.Render(c.Title),
		"",
		bodyStyle.Render(c.Message),
		"",
		lipgloss.JoinHorizontal(lipgloss.Center, confirmBtn, "  ", cancelBtn),
	}, "\n")

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(accent).
		Background(lipgloss.Color("#0F172A")).
		Padding(1, 2).
		Width(boxW)

	return box.Render(content)
}

// ChoiceOption is a single selectable action inside a ChoiceModal.
type ChoiceOption struct {
	Key         string // single-key shortcut, e.g. "d", "s", "1"
	ID          string
	Label       string
	Description string
	Danger      bool
}

// ChoiceModal displays a list of keyboard-selectable choices (Quit dialog, Copy menu, etc.).
type ChoiceModal struct {
	ID         string
	Title      string
	Subtitle   string
	Options    []ChoiceOption
	Cursor     int
	FooterHint string
	Payload    any
}

// ChoiceResult carries the chosen option ID or cancellation state.
type ChoiceResult struct {
	Done     bool
	Canceled bool
	OptionID string
}

// NewChoiceModal creates a new ChoiceModal.
func NewChoiceModal(id, title, subtitle string, options []ChoiceOption, payload any) *ChoiceModal {
	return &ChoiceModal{
		ID:       id,
		Title:    title,
		Subtitle: subtitle,
		Options:  options,
		Payload:  payload,
	}
}

// Update handles navigation and hotkey selection for ChoiceModal.
func (m *ChoiceModal) Update(msg tea.KeyMsg) ChoiceResult {
	key := msg.String()
	switch key {
	case "esc", "ctrl+c":
		return ChoiceResult{Done: true, Canceled: true}
	case "up", "k":
		if m.Cursor > 0 {
			m.Cursor--
		} else if len(m.Options) > 0 {
			m.Cursor = len(m.Options) - 1
		}
		return ChoiceResult{}
	case "down", "j", "tab":
		if len(m.Options) > 0 {
			m.Cursor = (m.Cursor + 1) % len(m.Options)
		}
		return ChoiceResult{}
	case "enter", " ":
		if m.Cursor >= 0 && m.Cursor < len(m.Options) {
			return ChoiceResult{Done: true, OptionID: m.Options[m.Cursor].ID}
		}
		return ChoiceResult{Done: true, Canceled: true}
	}

	// Direct hotkey match (case-insensitive)
	lower := strings.ToLower(key)
	for _, opt := range m.Options {
		if opt.Key != "" && strings.ToLower(opt.Key) == lower {
			return ChoiceResult{Done: true, OptionID: opt.ID}
		}
	}
	return ChoiceResult{}
}

// View renders the ChoiceModal.
func (m *ChoiceModal) View(maxWidth int) string {
	boxW := 68
	if maxWidth > 0 && maxWidth-6 < boxW {
		boxW = maxWidth - 6
	}
	if boxW < 38 {
		boxW = 38
	}
	innerW := boxW - 6

	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#22D3EE"))
	subStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	keyStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#FACC15"))
	selBg := lipgloss.Color("#1E293B")

	lines := []string{titleStyle.Render(m.Title)}
	if m.Subtitle != "" {
		lines = append(lines, subStyle.Render(truncateText(m.Subtitle, innerW)))
	}
	lines = append(lines, "")

	for i, opt := range m.Options {
		prefix := "  "
		if i == m.Cursor {
			prefix = "▸ "
		}
		badge := ""
		if opt.Key != "" {
			badge = fmt.Sprintf("[%s] ", opt.Key)
		}
		labelText := opt.Label
		if opt.Description != "" {
			labelText = opt.Label + " — " + opt.Description
		}
		avail := innerW - runewidth.StringWidth(prefix+badge)
		if avail < 10 {
			avail = 10
		}
		labelText = truncateText(labelText, avail)

		fg := lipgloss.Color("#E2E8F0")
		if opt.Danger {
			fg = lipgloss.Color("#F87171")
		}
		line := prefix + keyStyle.Render(badge) + lipgloss.NewStyle().Foreground(fg).Bold(i == m.Cursor).Render(labelText)
		if i == m.Cursor {
			line = lipgloss.NewStyle().Background(selBg).Width(innerW).Render(line)
		}
		lines = append(lines, line)
	}

	footerHint := m.FooterHint
	if footerHint == "" {
		footerHint = "↑/↓ Navigate  Enter/Hotkey Select  Esc Cancel"
	}
	lines = append(lines, "", subStyle.Render(footerHint))

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#818CF8")).
		Background(lipgloss.Color("#0F172A")).
		Padding(1, 2).
		Width(boxW)

	return box.Render(strings.Join(lines, "\n"))
}

// TextViewerModal displays scrollable read-only tabular/text content (Sync History, Help, etc.).
type TextViewerModal struct {
	Title         string
	Subtitle      string
	Lines         []string
	Scroll        int
	EmptyText     string
	LinesFmt      string
	ZeroLinesText string
	FooterHint    string
}

// Update handles scrolling and closing for TextViewerModal. Returns true when closed.
func (v *TextViewerModal) Update(msg tea.KeyMsg, visibleHeight int) bool {
	if visibleHeight < 5 {
		visibleHeight = 5
	}
	maxScroll := len(v.Lines) - visibleHeight
	if maxScroll < 0 {
		maxScroll = 0
	}
	switch msg.String() {
	case "esc", "q", "enter", "ctrl+c":
		return true
	case "up", "k":
		if v.Scroll > 0 {
			v.Scroll--
		}
	case "down", "j":
		if v.Scroll < maxScroll {
			v.Scroll++
		}
	case "pgup", "ctrl+u":
		v.Scroll -= visibleHeight
		if v.Scroll < 0 {
			v.Scroll = 0
		}
	case "pgdown", "ctrl+d":
		v.Scroll += visibleHeight
		if v.Scroll > maxScroll {
			v.Scroll = maxScroll
		}
	case "home", "g":
		v.Scroll = 0
	case "end", "G":
		v.Scroll = maxScroll
	}
	return false
}

// View renders the scrollable viewer modal.
func (v *TextViewerModal) View(maxWidth, maxHeight int) string {
	boxW := maxWidth - 8
	if boxW > 106 {
		boxW = 106
	}
	if boxW < 44 {
		boxW = 44
	}
	innerW := boxW - 6

	visibleH := maxHeight - 10
	if visibleH < 6 {
		visibleH = 6
	}
	if visibleH > 28 {
		visibleH = 28
	}

	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#22D3EE"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))

	start := v.Scroll
	if start > len(v.Lines) {
		start = len(v.Lines)
	}
	end := start + visibleH
	if end > len(v.Lines) {
		end = len(v.Lines)
	}

	var body []string
	if len(v.Lines) == 0 {
		emptyTxt := v.EmptyText
		if emptyTxt == "" {
			emptyTxt = "(No records)"
		}
		body = append(body, dimStyle.Render(emptyTxt))
	} else {
		for _, line := range v.Lines[start:end] {
			body = append(body, line)
		}
	}

	linesFmt := v.LinesFmt
	if linesFmt == "" {
		linesFmt = "Lines %d-%d of %d"
	}
	scrollInfo := fmt.Sprintf(linesFmt, start+1, end, len(v.Lines))
	if len(v.Lines) == 0 {
		scrollInfo = v.ZeroLinesText
		if scrollInfo == "" {
			scrollInfo = "0 lines"
		}
	}
	footerHint := v.FooterHint
	if footerHint == "" {
		footerHint = "↑/↓ Scroll  PgUp/PgDn Page  Esc/Enter Close"
	}

	out := []string{titleStyle.Render(v.Title)}
	if v.Subtitle != "" {
		out = append(out, dimStyle.Render(truncateText(v.Subtitle, innerW)))
	}
	out = append(out, dimStyle.Render(strings.Repeat("─", innerW)))
	out = append(out, body...)
	out = append(out, dimStyle.Render(strings.Repeat("─", innerW)))
	out = append(out, dimStyle.Render(scrollInfo+"   "+footerHint))

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#22D3EE")).
		Background(lipgloss.Color("#0F172A")).
		Padding(1, 2).
		Width(boxW)

	return box.Render(strings.Join(out, "\n"))
}

// CommandItem describes an entry in the Ctrl+P Command Palette.
type CommandItem struct {
	ID       string
	Category string
	Title    string
	Hint     string
	Shortcut string
}

// PaletteModal implements an interactive fuzzy-searchable Command Palette.
type PaletteModal struct {
	Title     string
	EmptyText string
	FooterFmt string
	Items     []CommandItem
	Query     string
	Filtered  []CommandItem
	Cursor    int
}

// NewPaletteModal initializes a Command Palette with all available actions.
func NewPaletteModal(items []CommandItem) *PaletteModal {
	p := &PaletteModal{Items: items}
	p.applyFilter()
	return p
}

func (p *PaletteModal) applyFilter() {
	q := strings.ToLower(strings.TrimSpace(p.Query))
	p.Filtered = p.Filtered[:0]
	if q == "" {
		p.Filtered = append(p.Filtered, p.Items...)
	} else {
		var tierTitle, tierMeta, tierFuzzy []CommandItem
		for _, it := range p.Items {
			titleLower := strings.ToLower(it.Title)
			metaLower := strings.ToLower(it.Category + " " + it.Title + " " + it.Hint + " " + it.Shortcut)
			switch {
			case strings.Contains(titleLower, q):
				tierTitle = append(tierTitle, it)
			case strings.Contains(metaLower, q):
				tierMeta = append(tierMeta, it)
			case fuzzyMatch(q, metaLower):
				tierFuzzy = append(tierFuzzy, it)
			}
		}
		p.Filtered = append(p.Filtered, tierTitle...)
		p.Filtered = append(p.Filtered, tierMeta...)
		p.Filtered = append(p.Filtered, tierFuzzy...)
	}
	if p.Cursor >= len(p.Filtered) {
		p.Cursor = len(p.Filtered) - 1
	}
	if p.Cursor < 0 {
		p.Cursor = 0
	}
}

func fuzzyMatch(query, target string) bool {
	if strings.Contains(target, query) {
		return true
	}
	// Subsequence match across space-separated tokens
	for _, tok := range strings.Fields(query) {
		if !subsequenceMatch(tok, target) {
			return false
		}
	}
	return true
}

func subsequenceMatch(needle, haystack string) bool {
	nr := []rune(needle)
	hr := []rune(haystack)
	ni := 0
	for _, r := range hr {
		if ni < len(nr) && r == nr[ni] {
			ni++
		}
	}
	return ni == len(nr)
}

// Update handles typing, navigation, and selection inside the Command Palette.
func (p *PaletteModal) Update(msg tea.KeyMsg) ChoiceResult {
	switch msg.Type {
	case tea.KeyEsc, tea.KeyCtrlC:
		return ChoiceResult{Done: true, Canceled: true}
	case tea.KeyEnter:
		if p.Cursor >= 0 && p.Cursor < len(p.Filtered) {
			return ChoiceResult{Done: true, OptionID: p.Filtered[p.Cursor].ID}
		}
		return ChoiceResult{Done: true, Canceled: true}
	case tea.KeyUp, tea.KeyCtrlK:
		if p.Cursor > 0 {
			p.Cursor--
		} else if len(p.Filtered) > 0 {
			p.Cursor = len(p.Filtered) - 1
		}
		return ChoiceResult{}
	case tea.KeyDown, tea.KeyCtrlJ, tea.KeyTab:
		if len(p.Filtered) > 0 {
			p.Cursor = (p.Cursor + 1) % len(p.Filtered)
		}
		return ChoiceResult{}
	case tea.KeyBackspace:
		runes := []rune(p.Query)
		if len(runes) > 0 {
			p.Query = string(runes[:len(runes)-1])
			p.applyFilter()
		}
		return ChoiceResult{}
	case tea.KeyRunes:
		p.Query += string(msg.Runes)
		p.applyFilter()
		return ChoiceResult{}
	case tea.KeySpace:
		p.Query += " "
		p.applyFilter()
		return ChoiceResult{}
	}
	return ChoiceResult{}
}

// View renders the Command Palette modal.
func (p *PaletteModal) View(maxWidth, maxHeight int) string {
	boxW := 78
	if maxWidth > 0 && maxWidth-8 < boxW {
		boxW = maxWidth - 8
	}
	if boxW < 42 {
		boxW = 42
	}
	innerW := boxW - 6

	visible := maxHeight - 12
	if visible < 5 {
		visible = 5
	}
	if visible > 14 {
		visible = 14
	}

	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#22D3EE"))
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	catStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#818CF8")).Bold(true)
	keyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#FACC15"))

	queryBox := lipgloss.NewStyle().
		Border(lipgloss.NormalBorder()).
		BorderForeground(lipgloss.Color("#22D3EE")).
		Width(innerW - 2).
		Padding(0, 1).
		Render("> " + p.Query + "█")

	title := p.Title
	if title == "" {
		title = "Command Palette"
	}
	lines := []string{
		titleStyle.Render(title),
		queryBox,
	}

	if len(p.Filtered) == 0 {
		emptyTxt := p.EmptyText
		if emptyTxt == "" {
			emptyTxt = "  No matching commands"
		}
		lines = append(lines, dimStyle.Render(emptyTxt))
	} else {
		start := 0
		if p.Cursor >= visible {
			start = p.Cursor - visible + 1
		}
		end := start + visible
		if end > len(p.Filtered) {
			end = len(p.Filtered)
		}
		for i := start; i < end; i++ {
			it := p.Filtered[i]
			prefix := "  "
			if i == p.Cursor {
				prefix = "▸ "
			}
			cat := fmt.Sprintf("[%s] ", it.Category)
			right := ""
			if it.Shortcut != "" {
				right = " " + it.Shortcut
			}
			avail := innerW - runewidth.StringWidth(prefix+cat+right)
			if avail < 10 {
				avail = 10
			}
			mainText := it.Title
			if it.Hint != "" {
				mainText += " · " + it.Hint
			}
			mainText = truncateText(mainText, avail)
			pad := innerW - runewidth.StringWidth(prefix+cat+mainText+right)
			if pad < 0 {
				pad = 0
			}

			row := prefix +
				catStyle.Render(cat) +
				lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(i == p.Cursor).Render(mainText) +
				strings.Repeat(" ", pad) +
				keyStyle.Render(right)

			if i == p.Cursor {
				row = lipgloss.NewStyle().Background(lipgloss.Color("#1E293B")).Width(innerW).Render(row)
			}
			lines = append(lines, row)
		}
	}

	footerFmt := p.FooterFmt
	if footerFmt == "" {
		footerFmt = "%d commands  ↑/↓ Navigate  Enter Run  Esc Close"
	}
	lines = append(lines, "", dimStyle.Render(fmt.Sprintf(footerFmt, len(p.Filtered))))

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#22D3EE")).
		Background(lipgloss.Color("#0F172A")).
		Padding(1, 2).
		Width(boxW)

	return box.Render(strings.Join(lines, "\n"))
}

func truncateText(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if runewidth.StringWidth(s) <= maxW {
		return s
	}
	if maxW <= 1 {
		return runewidth.Truncate(s, maxW, "")
	}
	return runewidth.Truncate(s, maxW, "…")
}
