package components

import (
	"fmt"
	"strings"

	"github.com/atotto/clipboard"
)

// WriteClipboard writes text to the OS clipboard and returns any underlying error.
func WriteClipboard(text string) error {
	return clipboard.WriteAll(text)
}

// CopyToClipboard writes text to the OS clipboard and returns a friendly status message.
// On headless or restricted environments where clipboard access fails, it falls back
// gracefully without returning a fatal error.
func CopyToClipboard(label, text string) (msg string, copied bool) {
	if strings.TrimSpace(text) == "" {
		return "Nothing to copy", false
	}
	if err := clipboard.WriteAll(text); err != nil {
		preview := text
		if idx := strings.IndexByte(preview, '\n'); idx >= 0 {
			preview = preview[:idx] + " ..."
		}
		if len(preview) > 72 {
			preview = preview[:72] + "..."
		}
		return fmt.Sprintf("Clipboard unavailable (%v) — %s: %s", err, label, preview), false
	}
	return fmt.Sprintf("Copied %s to clipboard", label), true
}
