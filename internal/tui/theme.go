package tui

import (
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"
)

// Palette colors — crisp dark theme tuned for Windows Terminal, macOS, and Linux.
const (
	ColorCyan     = lipgloss.Color("#22D3EE")
	ColorIndigo   = lipgloss.Color("#818CF8")
	ColorGreen    = lipgloss.Color("#22C55E")
	ColorYellow   = lipgloss.Color("#FACC15")
	ColorRed      = lipgloss.Color("#F87171")
	ColorMuted    = lipgloss.Color("#6B7280")
	ColorSubtle   = lipgloss.Color("#94A3B8")
	ColorText     = lipgloss.Color("#E2E8F0")
	ColorBright   = lipgloss.Color("#F8FAFC")
	ColorBgDark   = lipgloss.Color("#0F172A")
	ColorBgPanel  = lipgloss.Color("#1E293B")
	ColorBgSelect = lipgloss.Color("#1E3A5F")
	ColorBorder   = lipgloss.Color("#334155")
)

var (
	styleBrand       = lipgloss.NewStyle().Bold(true).Foreground(ColorBgDark).Background(ColorCyan).Padding(0, 1)
	styleHeaderBg    = lipgloss.NewStyle().Background(ColorBgPanel).Foreground(ColorText)
	styleHeaderDim   = lipgloss.NewStyle().Foreground(ColorSubtle)
	styleHeaderValue = lipgloss.NewStyle().Foreground(ColorBright).Bold(true)
	styleRunning     = lipgloss.NewStyle().Foreground(ColorGreen).Bold(true)
	styleStopped     = lipgloss.NewStyle().Foreground(ColorRed).Bold(true)
	styleWarn        = lipgloss.NewStyle().Foreground(ColorYellow).Bold(true)
	styleErr         = lipgloss.NewStyle().Foreground(ColorRed).Bold(true)
	styleOK          = lipgloss.NewStyle().Foreground(ColorGreen)
	styleMuted       = lipgloss.NewStyle().Foreground(ColorMuted)
	styleCyan        = lipgloss.NewStyle().Foreground(ColorCyan).Bold(true)
	styleIndigo      = lipgloss.NewStyle().Foreground(ColorIndigo).Bold(true)

	styleTabActive = lipgloss.NewStyle().
			Bold(true).
			Foreground(ColorBgDark).
			Background(ColorCyan).
			Padding(0, 1)
	styleTabInactive = lipgloss.NewStyle().
				Foreground(ColorSubtle).
				Background(ColorBgPanel).
				Padding(0, 1)

	styleSubTabActive = lipgloss.NewStyle().
				Bold(true).
				Foreground(ColorBright).
				Background(ColorIndigo).
				Padding(0, 1)
	styleSubTabInactive = lipgloss.NewStyle().
				Foreground(ColorSubtle).
				Background(ColorBgPanel).
				Padding(0, 1)

	styleTableHeader = lipgloss.NewStyle().
				Bold(true).
				Foreground(ColorCyan).
				Background(ColorBgPanel)
	styleRowSelected = lipgloss.NewStyle().
				Background(ColorBgSelect).
				Foreground(ColorBright).
				Bold(true)
	styleRowNormal = lipgloss.NewStyle().
			Foreground(ColorText)

	stylePanelBorder = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(ColorBorder)
	stylePanelFocused = lipgloss.NewStyle().
				Border(lipgloss.RoundedBorder()).
				BorderForeground(ColorCyan)

	styleFooter = lipgloss.NewStyle().
			Background(ColorBgPanel).
			Foreground(ColorSubtle).
			Padding(0, 1)
	styleFooterKey = lipgloss.NewStyle().
			Background(ColorBgPanel).
			Foreground(ColorYellow).
			Bold(true)
	styleFilterBar = lipgloss.NewStyle().
			Foreground(ColorText).
			Background(ColorBgPanel).
			Padding(0, 1)
)

// DisplayWidth returns the visual terminal cell width of s using go-runewidth.
func DisplayWidth(s string) int {
	return runewidth.StringWidth(s)
}

// Truncate safely shortens s to at most maxWidth terminal cells without splitting wide CJK/emoji runes.
func Truncate(s string, maxWidth int) string {
	if maxWidth <= 0 {
		return ""
	}
	s = sanitizeSingleLine(s)
	if runewidth.StringWidth(s) <= maxWidth {
		return s
	}
	if maxWidth == 1 {
		return runewidth.Truncate(s, 1, "")
	}
	return runewidth.Truncate(s, maxWidth, "…")
}

// PadRight truncates or right-pads s to exactly width terminal cells.
func PadRight(s string, width int) string {
	if width <= 0 {
		return ""
	}
	t := Truncate(s, width)
	w := runewidth.StringWidth(t)
	if w < width {
		return t + strings.Repeat(" ", width-w)
	}
	return t
}

// PadLeft truncates or left-pads s to exactly width terminal cells.
func PadLeft(s string, width int) string {
	if width <= 0 {
		return ""
	}
	t := Truncate(s, width)
	w := runewidth.StringWidth(t)
	if w < width {
		return strings.Repeat(" ", width-w) + t
	}
	return t
}

var (
	ansiOSCPattern = regexp.MustCompile(`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)
	ansiCSIPattern = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)
	ansiESCPattern = regexp.MustCompile(`\x1b[@-Z\\-_]`)
)

// SanitizeTerminalText strips ANSI/VT100 escape sequences and C0/C1 control characters
// so untrusted remote node names, logs, or errors cannot manipulate terminal state.
func SanitizeTerminalText(s string) string {
	if s == "" {
		return ""
	}
	s = ansiOSCPattern.ReplaceAllString(s, "")
	s = ansiCSIPattern.ReplaceAllString(s, "")
	s = ansiESCPattern.ReplaceAllString(s, "")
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

func sanitizeSingleLine(s string) string {
	return SanitizeTerminalText(s)
}

// FormatLatency renders a color-coded latency cell padded to width.
func FormatLatency(ms int, status string, width int) string {
	var raw string
	var st lipgloss.Style
	switch {
	case status == "dead":
		raw = "DEAD"
		st = styleErr
	case ms <= 0:
		raw = "-"
		st = styleMuted
	case ms < 100:
		raw = fmt.Sprintf("%dms", ms)
		st = styleOK
	case ms <= 300:
		raw = fmt.Sprintf("%dms", ms)
		st = styleWarn
	default:
		raw = fmt.Sprintf("%dms", ms)
		st = styleErr
	}
	return st.Render(PadLeft(raw, width))
}

// FormatNodeStatusDot returns a styled status indicator for a node.
func FormatNodeStatusDot(status string, enabled bool, unsupported string) string {
	if unsupported != "" {
		return styleMuted.Render("⊘")
	}
	if !enabled {
		return styleMuted.Render("○")
	}
	switch status {
	case "alive":
		return styleOK.Render("●")
	case "dead":
		return styleErr.Render("✕")
	default:
		return styleMuted.Render("○")
	}
}

// FormatEnabledDot returns a colored dot for enabled/disabled records.
func FormatEnabledDot(enabled bool) string {
	if enabled {
		return styleOK.Render("●")
	}
	return styleMuted.Render("○")
}

// FormatSyncStatus renders a styled sync status string padded to width.
func FormatSyncStatus(status string, width int) string {
	s := strings.ToLower(strings.TrimSpace(status))
	if s == "" {
		s = "idle"
	}
	padded := PadRight(s, width)
	switch s {
	case "ok":
		return styleOK.Render(padded)
	case "syncing":
		return styleWarn.Render(padded)
	case "error":
		return styleErr.Render(padded)
	default:
		return styleMuted.Render(padded)
	}
}

// FormatVerifyStatus renders verify status badge padded to width.
func FormatVerifyStatus(status string, width int) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "ok":
		return styleOK.Render(PadRight("OK", width))
	case "error":
		return styleErr.Render(PadRight("ERR", width))
	default:
		return styleMuted.Render(PadRight("-", width))
	}
}

// FormatBytes formats a byte count into human-readable units.
func FormatBytes(b int64) string {
	if b < 0 {
		b = 0
	}
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%dB", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit && exp < 4; n /= unit {
		div *= unit
		exp++
	}
	suffixes := []string{"KB", "MB", "GB", "TB", "PB"}
	return fmt.Sprintf("%.1f%s", float64(b)/float64(div), suffixes[exp])
}

// FormatSpeed formats bytes/sec into compact human-readable throughput.
func FormatSpeed(bps int64) string {
	return FormatBytes(bps) + "/s"
}

// FormatTraffic renders subscription used/total quota text.
func FormatTraffic(used, total int64) string {
	if total <= 0 && used <= 0 {
		return "-"
	}
	if total <= 0 {
		return FormatBytes(used)
	}
	pct := int((used * 100) / total)
	if pct > 100 {
		pct = 100
	}
	return fmt.Sprintf("%s/%s (%d%%)", FormatBytes(used), FormatBytes(total), pct)
}

// FormatExpire formats a Unix timestamp expiration date.
func FormatExpire(ts int64) string {
	if ts <= 0 {
		return "-"
	}
	t := time.Unix(ts, 0)
	return t.Format("2006-01-02")
}

// FormatTimeShort formats a Unix timestamp into HH:MM:SS or MM-DD HH:MM.
func FormatTimeShort(ts int64) string {
	if ts <= 0 {
		return "-"
	}
	t := time.Unix(ts, 0)
	now := time.Now()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04:05")
	}
	return t.Format("01-02 15:04")
}

// RedactURL hides query parameters / userinfo tokens in subscription URLs for safe display.
func RedactURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "-"
	}
	if strings.HasPrefix(raw, "manual://") {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" {
		return raw
	}
	if u.User != nil {
		u.User = url.User("***")
	}
	if u.RawQuery != "" {
		u.RawQuery = "***"
	}
	// Also redact long token-looking last path segment
	if len(u.Path) > 24 {
		u.Path = u.Path[:12] + "/***"
	}
	return u.String()
}

// FormatBoundPorts renders a slice of bound ports as compact text.
func FormatBoundPorts(ports []int) string {
	if len(ports) == 0 {
		return "-"
	}
	parts := make([]string, 0, len(ports))
	for i, p := range ports {
		if i >= 3 {
			parts = append(parts, fmt.Sprintf("+%d", len(ports)-3))
			break
		}
		parts = append(parts, fmt.Sprintf(":%d", p))
	}
	return strings.Join(parts, ",")
}

// ParseCSVList splits a comma-separated list into trimmed non-empty strings.
func ParseCSVList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	raw := strings.Split(s, ",")
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		if v := strings.TrimSpace(item); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// ClampCursor keeps cursor inside [0, count-1] (or 0 when empty).
func ClampCursor(cursor, count int) int {
	if count <= 0 {
		return 0
	}
	if cursor < 0 {
		return 0
	}
	if cursor >= count {
		return count - 1
	}
	return cursor
}

// WindowRange calculates visible [start, end) slice indices for a scrollable list.
func WindowRange(cursor, total, visible int) (start, end int) {
	if total <= 0 || visible <= 0 {
		return 0, 0
	}
	if total <= visible {
		return 0, total
	}
	start = cursor - visible/2
	if start < 0 {
		start = 0
	}
	if start+visible > total {
		start = total - visible
	}
	return start, start + visible
}
