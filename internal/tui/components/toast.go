package components

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
)

var (
	toastOSCPattern = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	toastCSIPattern = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	toastESCPattern = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

func sanitizeTerminal(s string) string {
	s = toastOSCPattern.ReplaceAllString(s, "")
	s = toastCSIPattern.ReplaceAllString(s, "")
	s = toastESCPattern.ReplaceAllString(s, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch {
		case r == '\r' || r == '\n' || r == '\t':
			b.WriteByte(' ')
		case r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f):
			continue
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// ToastLevel classifies the severity of a transient toast notification.
type ToastLevel int

const (
	ToastInfo ToastLevel = iota
	ToastSuccess
	ToastWarn
	ToastError
)

// Toast represents a temporary status banner displayed above the footer.
type Toast struct {
	Level     ToastLevel
	Message   string
	ExpiresAt time.Time
}

// Active reports whether the toast should still be rendered.
func (t Toast) Active(now time.Time) bool {
	if t.Message == "" {
		return false
	}
	if t.ExpiresAt.IsZero() {
		return true
	}
	return now.Before(t.ExpiresAt)
}

// RenderToast renders a single-line colored toast bar fitted to width.
func RenderToast(t Toast, width int) string {
	if t.Message == "" || width <= 0 {
		return ""
	}
	var icon string
	var fg, bg lipgloss.Color
	switch t.Level {
	case ToastSuccess:
		icon = "✓ "
		fg = lipgloss.Color("#DCFCE7")
		bg = lipgloss.Color("#14532D")
	case ToastWarn:
		icon = "⚠ "
		fg = lipgloss.Color("#FEF9C3")
		bg = lipgloss.Color("#713F12")
	case ToastError:
		icon = "✕ "
		fg = lipgloss.Color("#FEE2E2")
		bg = lipgloss.Color("#7F1D1D")
	default:
		icon = "ℹ "
		fg = lipgloss.Color("#E0F2FE")
		bg = lipgloss.Color("#0C4A6E")
	}

	raw := icon + strings.TrimSpace(sanitizeTerminal(t.Message))
	maxInner := width - 2
	if maxInner < 4 {
		maxInner = 4
	}
	if runewidth.StringWidth(raw) > maxInner {
		raw = runewidth.Truncate(raw, maxInner, "…")
	}

	style := lipgloss.NewStyle().
		Foreground(fg).
		Background(bg).
		Bold(true).
		Padding(0, 1).
		Width(width)
	return style.Render(raw)
}

// ProgressState tracks an ongoing background operation (probe or sync).
type ProgressState struct {
	Active    bool
	Label     string
	Completed int
	Total     int
	Succeeded int
	Failed    int
	Detail    string
}

// RenderProgressBar renders a compact inline progress bar suitable for the header or status strip.
func RenderProgressBar(p ProgressState, barWidth int) string {
	if !p.Active {
		return ""
	}
	if barWidth < 6 {
		barWidth = 6
	}
	filled := 0
	pct := 0
	if p.Total > 0 {
		if p.Completed > p.Total {
			p.Completed = p.Total
		}
		filled = (p.Completed * barWidth) / p.Total
		pct = (p.Completed * 100) / p.Total
	}
	bar := strings.Repeat("█", filled) + strings.Repeat("░", barWidth-filled)

	barStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#22D3EE"))
	labelStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#FACC15")).Bold(true)
	dimStyle := lipgloss.NewStyle().Foreground(lipgloss.Color("#94A3B8"))

	if p.Total > 0 {
		out := fmt.Sprintf("%s [%s] %d/%d (%d%%)",
			labelStyle.Render(p.Label),
			barStyle.Render(bar),
			p.Completed, p.Total, pct,
		)
		if p.Succeeded > 0 || p.Failed > 0 {
			out += dimStyle.Render(fmt.Sprintf(" ok:%d err:%d", p.Succeeded, p.Failed))
		}
		return out
	}
	if p.Detail != "" {
		return labelStyle.Render(p.Label) + " " + dimStyle.Render(p.Detail)
	}
	return labelStyle.Render(p.Label + "...")
}
