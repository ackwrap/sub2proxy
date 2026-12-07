package components

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/atotto/clipboard"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
)

// FieldKind identifies the interactive widget type for a FormField.
type FieldKind int

const (
	FieldText FieldKind = iota
	FieldTextarea
	FieldToggle
	FieldSelect
)

// SelectOption is a single label/value pair inside a FieldSelect cycler.
type SelectOption struct {
	Label string
	Value string
}

// FormField defines a single editable field inside a FormModal.
type FormField struct {
	Key         string
	Label       string
	Kind        FieldKind
	Value       string
	BoolValue   bool
	Options     []SelectOption
	OptionIndex int
	Placeholder string
	Hint        string
	Required    bool
	Rows        int // height for FieldTextarea (default 4)
	cursor      int
	cursorInit  bool
}

func (f *FormField) ensureCursor() int {
	n := len([]rune(f.Value))
	if !f.cursorInit {
		f.cursor = n
		f.cursorInit = true
	}
	if f.cursor < 0 {
		f.cursor = 0
	}
	if f.cursor > n {
		f.cursor = n
	}
	return f.cursor
}

func (f *FormField) insertAtCursor(s string) {
	if s == "" {
		return
	}
	cur := f.ensureCursor()
	runes := []rune(f.Value)
	ins := []rune(s)
	next := make([]rune, 0, len(runes)+len(ins))
	next = append(next, runes[:cur]...)
	next = append(next, ins...)
	next = append(next, runes[cur:]...)
	f.Value = string(next)
	f.cursor = cur + len(ins)
}

func sanitizeSingleLineInput(s string) string {
	s = strings.ReplaceAll(s, "\x1b[200~", "")
	s = strings.ReplaceAll(s, "\x1b[201~", "")
	s = strings.TrimPrefix(s, "[200~")
	s = strings.TrimSuffix(s, "[201~")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r < 0x20 || r == 0x7f:
			continue
		case r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\ufeff' || r == '\u2060':
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func sanitizeTextareaInput(s string) string {
	s = strings.ReplaceAll(s, "\x1b[200~", "")
	s = strings.ReplaceAll(s, "\x1b[201~", "")
	s = strings.TrimPrefix(s, "[200~")
	s = strings.TrimSuffix(s, "[201~")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\u200b' || r == '\u200c' || r == '\u200d' || r == '\ufeff' || r == '\u2060':
			continue
		case r < 0x20 && r != '\n' && r != '\t':
			continue
		case r == 0x7f:
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// SelectedValue returns the active string value for text/textarea/select fields.
func (f *FormField) SelectedValue() string {
	if f.Kind == FieldSelect {
		if f.OptionIndex >= 0 && f.OptionIndex < len(f.Options) {
			return f.Options[f.OptionIndex].Value
		}
		return f.Value
	}
	return f.Value
}

// SelectedLabel returns the display label for FieldSelect.
func (f *FormField) SelectedLabel() string {
	if f.Kind == FieldSelect && f.OptionIndex >= 0 && f.OptionIndex < len(f.Options) {
		return f.Options[f.OptionIndex].Label
	}
	return f.Value
}

// FormAction represents the outcome of processing a key event in a FormModal.
type FormAction int

const (
	FormActionNone FormAction = iota
	FormActionSubmit
	FormActionPreview
	FormActionCancel
)

// FormModal is a reusable, scrollable multi-field interactive form dialog.
// It supports text fields, multi-line textareas, boolean toggles, enum select cyclers,
// an optional live preview pane, and Submit/Preview/Cancel buttons.
type FormModal struct {
	ID                  string
	Title               string
	Subtitle            string
	Fields              []*FormField
	Focus               int // 0..len(Fields)-1 are fields; len(Fields).. are action buttons
	SubmitLabel         string
	CancelLabel         string
	HasPreview          bool
	PreviewLabel        string
	PreviewTitle        string
	DefaultPreviewTitle string
	PreviewLines        []string
	PreviewErr          string
	PreviewLoading      bool
	ErrorMsg            string
	WarningMsg          string
	HelpText            string
	MoreAboveText       string
	MoreBelowText       string
	LoadingText         string
	MoreItemsFmt        string
	RequiredErrFmt      string
	ToggleOnText        string
	ToggleOffText       string
	SelectNoneText      string
	Payload             any
	scrollOffset        int
}

// NewFormModal constructs a FormModal and syncs any FieldSelect option indices with initial values.
func NewFormModal(id, title, subtitle string, fields []*FormField) *FormModal {
	for _, f := range fields {
		if f.Kind == FieldSelect && len(f.Options) > 0 {
			matched := false
			for i, opt := range f.Options {
				if opt.Value == f.Value {
					f.OptionIndex = i
					matched = true
					break
				}
			}
			if !matched {
				if f.OptionIndex < 0 || f.OptionIndex >= len(f.Options) {
					f.OptionIndex = 0
				}
				f.Value = f.Options[f.OptionIndex].Value
			}
		}
		if f.Kind == FieldTextarea && f.Rows <= 0 {
			f.Rows = 4
		}
	}
	return &FormModal{
		ID:           id,
		Title:        title,
		Subtitle:     subtitle,
		Fields:       fields,
		SubmitLabel:  "Save (Ctrl+S)",
		PreviewLabel: "Preview (F2)",
	}
}

func (m *FormModal) buttonCount() int {
	if m.HasPreview {
		return 3 // Preview, Submit, Cancel
	}
	return 2 // Submit, Cancel
}

func (m *FormModal) totalFocusTargets() int {
	return len(m.Fields) + m.buttonCount()
}

func (m *FormModal) previewButtonIndex() int {
	if !m.HasPreview {
		return -1
	}
	return len(m.Fields)
}

func (m *FormModal) submitButtonIndex() int {
	if m.HasPreview {
		return len(m.Fields) + 1
	}
	return len(m.Fields)
}

func (m *FormModal) cancelButtonIndex() int {
	if m.HasPreview {
		return len(m.Fields) + 2
	}
	return len(m.Fields) + 1
}

// Field retrieves a field by key.
func (m *FormModal) Field(key string) *FormField {
	for _, f := range m.Fields {
		if f.Key == key {
			return f
		}
	}
	return nil
}

// String returns the trimmed string value of the named field.
func (m *FormModal) String(key string) string {
	f := m.Field(key)
	if f == nil {
		return ""
	}
	return strings.TrimSpace(f.SelectedValue())
}

// RawString returns the untrimmed string value of the named field (useful for multi-line textarea or passwords).
func (m *FormModal) RawString(key string) string {
	f := m.Field(key)
	if f == nil {
		return ""
	}
	return f.SelectedValue()
}

// Bool returns the boolean value of the named toggle field.
func (m *FormModal) Bool(key string) bool {
	f := m.Field(key)
	if f == nil {
		return false
	}
	return f.BoolValue
}

// Int parses an integer field, returning defaultVal if empty.
func (m *FormModal) Int(key string, defaultVal int) (int, error) {
	s := m.String(key)
	if s == "" {
		return defaultVal, nil
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid integer for %s: %q", key, s)
	}
	return v, nil
}

// Int64 parses an int64 field, returning defaultVal if empty.
func (m *FormModal) Int64(key string, defaultVal int64) (int64, error) {
	s := m.String(key)
	if s == "" {
		return defaultVal, nil
	}
	v, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid number for %s: %q", key, s)
	}
	return v, nil
}

// ValidateRequired checks required fields and populates ErrorMsg on failure.
func (m *FormModal) ValidateRequired() bool {
	reqFmt := m.RequiredErrFmt
	if reqFmt == "" {
		reqFmt = "%s is required"
	}
	for _, f := range m.Fields {
		if f.Required && strings.TrimSpace(f.SelectedValue()) == "" {
			m.ErrorMsg = fmt.Sprintf(reqFmt, f.Label)
			return false
		}
	}
	m.ErrorMsg = ""
	return true
}

// Update processes keyboard events for the form modal.
func (m *FormModal) Update(msg tea.KeyMsg) FormAction {
	key := msg.String()

	switch key {
	case "esc", "ctrl+c":
		return FormActionCancel
	case "ctrl+s":
		if m.ValidateRequired() {
			return FormActionSubmit
		}
		return FormActionNone
	case "f2", "ctrl+p":
		if m.HasPreview {
			return FormActionPreview
		}
		return FormActionNone
	case "tab":
		m.Focus = (m.Focus + 1) % m.totalFocusTargets()
		return FormActionNone
	case "shift+tab":
		m.Focus--
		if m.Focus < 0 {
			m.Focus = m.totalFocusTargets() - 1
		}
		return FormActionNone
	}

	// If focused on one of the bottom buttons:
	if m.Focus >= len(m.Fields) {
		switch key {
		case "left", "h", "up":
			m.Focus--
			if m.Focus < 0 {
				m.Focus = m.totalFocusTargets() - 1
			}
			return FormActionNone
		case "right", "l", "down":
			m.Focus = (m.Focus + 1) % m.totalFocusTargets()
			return FormActionNone
		case "enter", " ":
			switch m.Focus {
			case m.previewButtonIndex():
				return FormActionPreview
			case m.submitButtonIndex():
				if m.ValidateRequired() {
					return FormActionSubmit
				}
				return FormActionNone
			case m.cancelButtonIndex():
				return FormActionCancel
			}
		}
		return FormActionNone
	}

	// Focused on an editable field:
	f := m.Fields[m.Focus]
	switch f.Kind {
	case FieldToggle:
		switch key {
		case "up":
			m.moveFocus(-1)
		case "down":
			m.moveFocus(1)
		case " ", "enter", "left", "right":
			f.BoolValue = !f.BoolValue
			m.ErrorMsg = ""
		}
	case FieldSelect:
		switch key {
		case "up":
			m.moveFocus(-1)
		case "down":
			m.moveFocus(1)
		case "left":
			if len(f.Options) > 0 {
				f.OptionIndex--
				if f.OptionIndex < 0 {
					f.OptionIndex = len(f.Options) - 1
				}
				f.Value = f.Options[f.OptionIndex].Value
				m.ErrorMsg = ""
			}
		case "right", " ", "enter":
			if len(f.Options) > 0 {
				f.OptionIndex = (f.OptionIndex + 1) % len(f.Options)
				f.Value = f.Options[f.OptionIndex].Value
				m.ErrorMsg = ""
			}
		}
	case FieldText:
		switch msg.Type {
		case tea.KeyUp:
			m.moveFocus(-1)
		case tea.KeyDown:
			m.moveFocus(1)
		case tea.KeyLeft:
			cur := f.ensureCursor()
			if cur > 0 {
				f.cursor = cur - 1
			}
		case tea.KeyRight:
			cur := f.ensureCursor()
			if cur < len([]rune(f.Value)) {
				f.cursor = cur + 1
			}
		case tea.KeyHome, tea.KeyCtrlA:
			f.ensureCursor()
			f.cursor = 0
		case tea.KeyEnd, tea.KeyCtrlE:
			f.cursor = len([]rune(f.Value))
			f.cursorInit = true
		case tea.KeyEnter:
			// Move to next field (or submit if on last field)
			if m.Focus < len(m.Fields)-1 {
				m.Focus++
			} else {
				m.Focus = m.submitButtonIndex()
			}
		case tea.KeyBackspace:
			cur := f.ensureCursor()
			runes := []rune(f.Value)
			if cur > 0 && cur <= len(runes) {
				f.Value = string(append(runes[:cur-1], runes[cur:]...))
				f.cursor = cur - 1
				m.ErrorMsg = ""
			}
		case tea.KeyDelete:
			cur := f.ensureCursor()
			runes := []rune(f.Value)
			if cur >= 0 && cur < len(runes) {
				f.Value = string(append(runes[:cur], runes[cur+1:]...))
				m.ErrorMsg = ""
			}
		case tea.KeyCtrlU:
			f.Value = ""
			f.cursor = 0
			f.cursorInit = true
			m.ErrorMsg = ""
		case tea.KeyCtrlV:
			if clip, err := clipboard.ReadAll(); err == nil {
				f.insertAtCursor(sanitizeSingleLineInput(clip))
				m.ErrorMsg = ""
			}
		case tea.KeySpace:
			f.insertAtCursor(" ")
			m.ErrorMsg = ""
		case tea.KeyRunes:
			f.insertAtCursor(sanitizeSingleLineInput(string(msg.Runes)))
			m.ErrorMsg = ""
		}
	case FieldTextarea:
		switch msg.Type {
		case tea.KeyUp:
			m.moveFocus(-1)
		case tea.KeyDown:
			m.moveFocus(1)
		case tea.KeyEnter:
			f.Value += "\n"
			m.ErrorMsg = ""
		case tea.KeyBackspace:
			runes := []rune(f.Value)
			if len(runes) > 0 {
				f.Value = string(runes[:len(runes)-1])
				m.ErrorMsg = ""
			}
		case tea.KeyCtrlU:
			f.Value = ""
			m.ErrorMsg = ""
		case tea.KeyCtrlV:
			if clip, err := clipboard.ReadAll(); err == nil {
				f.Value += sanitizeTextareaInput(clip)
				m.ErrorMsg = ""
			}
		case tea.KeySpace:
			f.Value += " "
			m.ErrorMsg = ""
		case tea.KeyRunes:
			// Preserve pasted newlines (bubbletea delivers bracketed paste as KeyRunes)
			f.Value += sanitizeTextareaInput(string(msg.Runes))
			m.ErrorMsg = ""
		}
	}

	return FormActionNone
}

func (m *FormModal) moveFocus(delta int) {
	n := m.totalFocusTargets()
	m.Focus = (m.Focus + delta + n) % n
}

// View renders the interactive FormModal sized cleanly to fit the viewport.
func (m *FormModal) View(maxWidth, maxHeight int) string {
	boxW := maxWidth - 8
	if boxW > 88 {
		boxW = 88
	}
	if boxW < 46 {
		boxW = 46
	}
	innerW := boxW - 6

	titleStyle := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#22D3EE"))
	subStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
	labelStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1"))
	focusLabelStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#22D3EE")).Bold(true)
	placeholderStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))
	errStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#F87171")).Bold(true)
	warnStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#FACC15")).Bold(true)
	hintStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#64748B"))

	// Determine visible field window so tall forms still fit in 80x24 terminals.
	budgetLines := maxHeight - 11
	if m.HasPreview && (m.PreviewLoading || len(m.PreviewLines) > 0 || m.PreviewErr != "") {
		budgetLines -= 6
	}
	if budgetLines < 5 {
		budgetLines = 5
	}

	// Render each field into lines and remember which line range corresponds to the focused field.
	type renderedField struct {
		lines []string
	}
	rendered := make([]renderedField, len(m.Fields))
	labelW := 20
	if innerW < 56 {
		labelW = 15
	}
	valueW := innerW - labelW - 3
	if valueW < 14 {
		valueW = 14
	}

	for i, f := range m.Fields {
		focused := i == m.Focus
		reqMark := ""
		if f.Required {
			reqMark = "*"
		}
		rawLabel := truncateText(f.Label+reqMark, labelW)
		padLabel := rawLabel + strings.Repeat(" ", maxInt(0, labelW-runewidth.StringWidth(rawLabel)))
		lbl := labelStyle.Render(padLabel)
		if focused {
			lbl = focusLabelStyle.Render(padLabel)
		}

		prefix := "  "
		if focused {
			prefix = "▸ "
		}

		switch f.Kind {
		case FieldToggle:
			boxText := m.ToggleOffText
			if boxText == "" {
				boxText = "[ ] OFF"
			}
			valStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))
			if f.BoolValue {
				boxText = m.ToggleOnText
				if boxText == "" {
					boxText = "[x] ON "
				}
				valStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#22C55E")).Bold(true)
			}
			extra := ""
			if f.Hint != "" {
				extra = " " + hintStyle.Render(truncateText(f.Hint, maxInt(6, valueW-9)))
			}
			row := prefix + lbl + " " + valStyle.Render(boxText) + extra
			if focused {
				row = lipgloss.NewStyle().Background(lipgloss.Color("#1E293B")).Width(innerW).Render(row)
			}
			rendered[i] = renderedField{lines: []string{row}}

		case FieldSelect:
			optLabel := f.SelectedLabel()
			if optLabel == "" {
				optLabel = m.SelectNoneText
				if optLabel == "" {
					optLabel = "(none)"
				}
			}
			optText := fmt.Sprintf("◀ %s ▶", truncateText(optLabel, maxInt(8, valueW-4)))
			valStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0"))
			if focused {
				valStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#FACC15")).Bold(true)
			}
			row := prefix + lbl + " " + valStyle.Render(optText)
			if focused {
				row = lipgloss.NewStyle().Background(lipgloss.Color("#1E293B")).Width(innerW).Render(row)
			}
			rendered[i] = renderedField{lines: []string{row}}

		case FieldText:
			val := f.Value
			var renderedVal string
			if val == "" && !focused && f.Placeholder != "" {
				renderedVal = placeholderStyle.Render(truncateText(f.Placeholder, valueW))
			} else if focused {
				disp := renderFocusedText(val, f.ensureCursor(), valueW)
				renderedVal = lipgloss.NewStyle().Foreground(lipgloss.Color("#F8FAFC")).Bold(true).Render(disp)
			} else {
				disp := middleEllipsis(val, valueW)
				renderedVal = lipgloss.NewStyle().Foreground(lipgloss.Color("#E2E8F0")).Render(disp)
			}
			row := prefix + lbl + " " + renderedVal
			if focused {
				row = lipgloss.NewStyle().Background(lipgloss.Color("#1E293B")).Width(innerW).Render(row)
			}
			rendered[i] = renderedField{lines: []string{row}}

		case FieldTextarea:
			headerRow := prefix + lbl
			if f.Hint != "" {
				headerRow += " " + hintStyle.Render(truncateText(f.Hint, valueW))
			}
			rows := f.Rows
			if rows < 2 {
				rows = 2
			}
			if maxHeight <= 26 && rows > 3 {
				rows = 3
			}
			rawLines := strings.Split(f.Value, "\n")
			if len(rawLines) > rows {
				rawLines = rawLines[len(rawLines)-rows:]
			}
			areaLines := make([]string, 0, rows)
			for rIdx := 0; rIdx < rows; rIdx++ {
				var ln string
				if rIdx < len(rawLines) {
					ln = rawLines[rIdx]
					if focused && rIdx == len(rawLines)-1 {
						ln += "█"
					}
				} else if rIdx == 0 && f.Value == "" && !focused {
					ln = placeholderStyle.Render(truncateText(f.Placeholder, innerW-6))
				}
				if runewidth.StringWidth(ln) > innerW-6 {
					ln = tailWidth(ln, innerW-6)
				}
				areaLines = append(areaLines, ln)
			}
			borderColor := lipgloss.Color("#334155")
			if focused {
				borderColor = lipgloss.Color("#22D3EE")
			}
			boxStr := lipgloss.NewStyle().
				Border(lipgloss.NormalBorder()).
				BorderForeground(borderColor).
				Width(innerW - 4).
				Padding(0, 1).
				Render(strings.Join(areaLines, "\n"))
			fLines := append([]string{headerRow}, strings.Split(boxStr, "\n")...)
			rendered[i] = renderedField{lines: fLines}
		}
	}

	// Flatten rendered field lines while tracking focused field's top/bottom line.
	var allFieldLines []string
	focusTop, focusBottom := 0, 0
	for i, rf := range rendered {
		if i == m.Focus {
			focusTop = len(allFieldLines)
			focusBottom = focusTop + len(rf.lines) - 1
		}
		allFieldLines = append(allFieldLines, rf.lines...)
	}

	// Adjust scrollOffset so the focused field is always visible.
	if m.Focus < len(m.Fields) {
		if focusTop < m.scrollOffset {
			m.scrollOffset = focusTop
		}
		if focusBottom >= m.scrollOffset+budgetLines {
			m.scrollOffset = focusBottom - budgetLines + 1
		}
	}
	if m.scrollOffset < 0 {
		m.scrollOffset = 0
	}
	maxOff := len(allFieldLines) - budgetLines
	if maxOff < 0 {
		maxOff = 0
	}
	if m.scrollOffset > maxOff {
		m.scrollOffset = maxOff
	}

	visibleEnd := m.scrollOffset + budgetLines
	if visibleEnd > len(allFieldLines) {
		visibleEnd = len(allFieldLines)
	}

	out := []string{titleStyle.Render(m.Title)}
	if m.Subtitle != "" {
		out = append(out, subStyle.Render(truncateText(m.Subtitle, innerW)))
	}
	out = append(out, subStyle.Render(strings.Repeat("─", innerW)))

	if m.scrollOffset > 0 {
		aboveTxt := m.MoreAboveText
		if aboveTxt == "" {
			aboveTxt = "  ▲ more fields above"
		}
		out = append(out, hintStyle.Render(aboveTxt))
	}
	out = append(out, allFieldLines[m.scrollOffset:visibleEnd]...)
	if visibleEnd < len(allFieldLines) {
		belowTxt := m.MoreBelowText
		if belowTxt == "" {
			belowTxt = "  ▼ more fields below (Tab / ↓)"
		}
		out = append(out, hintStyle.Render(belowTxt))
	}

	// Optional live Preview pane
	if m.HasPreview && (m.PreviewLoading || m.PreviewErr != "" || len(m.PreviewLines) > 0) {
		out = append(out, subStyle.Render(strings.Repeat("─", innerW)))
		pTitle := m.PreviewTitle
		if pTitle == "" {
			pTitle = m.DefaultPreviewTitle
			if pTitle == "" {
				pTitle = "Live Preview"
			}
		}
		out = append(out, lipgloss.NewStyle().Foreground(lipgloss.Color("#818CF8")).Bold(true).Render(pTitle))
		switch {
		case m.PreviewLoading:
			loadTxt := m.LoadingText
			if loadTxt == "" {
				loadTxt = "  Loading preview..."
			}
			out = append(out, subStyle.Render(loadTxt))
		case m.PreviewErr != "":
			out = append(out, errStyle.Render("  "+truncateText(m.PreviewErr, innerW-2)))
		default:
			maxPrev := 5
			if maxHeight > 32 {
				maxPrev = 7
			}
			moreFmt := m.MoreItemsFmt
			if moreFmt == "" {
				moreFmt = "  ... and %d more"
			}
			for i, pl := range m.PreviewLines {
				if i >= maxPrev {
					out = append(out, hintStyle.Render(fmt.Sprintf(moreFmt, len(m.PreviewLines)-maxPrev)))
					break
				}
				out = append(out, "  "+truncateText(pl, innerW-2))
			}
		}
	}

	if m.WarningMsg != "" {
		out = append(out, warnStyle.Render("⚠ "+truncateText(m.WarningMsg, innerW-2)))
	}
	if m.ErrorMsg != "" {
		out = append(out, errStyle.Render("✕ "+truncateText(m.ErrorMsg, innerW-2)))
	}

	// Buttons row
	out = append(out, "")
	activeBtn := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#22D3EE")).Padding(0, 2)
	previewActiveBtn := lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("#0F172A")).Background(lipgloss.Color("#818CF8")).Padding(0, 2)
	idleBtn := lipgloss.NewStyle().Foreground(lipgloss.Color("#CBD5E1")).Background(lipgloss.Color("#1E293B")).Padding(0, 2)

	cancelLbl := m.CancelLabel
	if cancelLbl == "" {
		cancelLbl = "Cancel (Esc)"
	}
	var btns []string
	if m.HasPreview {
		if m.Focus == m.previewButtonIndex() {
			btns = append(btns, previewActiveBtn.Render(m.PreviewLabel))
		} else {
			btns = append(btns, idleBtn.Render(m.PreviewLabel))
		}
	}
	if m.Focus == m.submitButtonIndex() {
		btns = append(btns, activeBtn.Render(m.SubmitLabel))
	} else {
		btns = append(btns, idleBtn.Render(m.SubmitLabel))
	}
	if m.Focus == m.cancelButtonIndex() {
		btns = append(btns, activeBtn.Render(cancelLbl))
	} else {
		btns = append(btns, idleBtn.Render(cancelLbl))
	}
	out = append(out, strings.Join(btns, "  "))

	helpLine := m.HelpText
	if helpLine == "" {
		helpLine = "Tab/↑/↓ Navigate  Space/←/→ Toggle/Cycle  Ctrl+S Save  Esc Cancel"
		if m.HasPreview {
			helpLine = "Tab/↑/↓ Nav  F2/Ctrl+P Preview  Ctrl+S Save  Esc Cancel"
		}
	}
	out = append(out, hintStyle.Render(truncateText(helpLine, innerW)))

	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#22D3EE")).
		Background(lipgloss.Color("#0F172A")).
		Padding(1, 2).
		Width(boxW)

	return box.Render(strings.Join(out, "\n"))
}

func renderFocusedText(val string, cur int, maxW int) string {
	if maxW <= 1 {
		return "█"
	}
	runes := []rune(val)
	if cur < 0 {
		cur = 0
	}
	if cur > len(runes) {
		cur = len(runes)
	}
	// Insert block cursor at cur (or replace/mark position with '|')
	withCursor := make([]rune, 0, len(runes)+1)
	withCursor = append(withCursor, runes[:cur]...)
	if cur == len(runes) {
		withCursor = append(withCursor, '█')
	} else {
		withCursor = append(withCursor, '▏')
		withCursor = append(withCursor, runes[cur:]...)
	}
	full := string(withCursor)
	if runewidth.StringWidth(full) <= maxW {
		return full
	}

	// Build a sliding window around cur with « / » indicators.
	budget := maxW - 2
	if budget < 4 {
		return tailWidth(full, maxW)
	}
	start := cur
	end := cur + 1
	w := runewidth.RuneWidth(withCursor[cur])
	// Expand left first so typing keeps context visible, then right.
	for start > 0 || end < len(withCursor) {
		progressed := false
		if start > 0 {
			rw := runewidth.RuneWidth(withCursor[start-1])
			if w+rw <= budget {
				start--
				w += rw
				progressed = true
			}
		}
		if end < len(withCursor) {
			rw := runewidth.RuneWidth(withCursor[end])
			if w+rw <= budget {
				w += rw
				end++
				progressed = true
			}
		}
		if !progressed {
			break
		}
	}
	var out strings.Builder
	if start > 0 {
		out.WriteRune('«')
	}
	out.WriteString(string(withCursor[start:end]))
	if end < len(withCursor) {
		out.WriteRune('»')
	}
	return out.String()
}

func middleEllipsis(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if runewidth.StringWidth(s) <= maxW {
		return s
	}
	if maxW <= 5 {
		return truncateText(s, maxW)
	}
	headW := (maxW - 1) * 60 / 100
	tailW := maxW - 1 - headW
	runes := []rune(s)
	hw := 0
	hi := 0
	for hi < len(runes) {
		rw := runewidth.RuneWidth(runes[hi])
		if hw+rw > headW {
			break
		}
		hw += rw
		hi++
	}
	tw := 0
	ti := len(runes)
	for ti > hi {
		rw := runewidth.RuneWidth(runes[ti-1])
		if tw+rw > tailW {
			break
		}
		tw += rw
		ti--
	}
	return string(runes[:hi]) + "…" + string(runes[ti:])
}

func tailWidth(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	runes := []rune(s)
	w := 0
	start := len(runes)
	for i := len(runes) - 1; i >= 0; i-- {
		rw := runewidth.RuneWidth(runes[i])
		if w+rw > maxW {
			break
		}
		w += rw
		start = i
	}
	return string(runes[start:])
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}
