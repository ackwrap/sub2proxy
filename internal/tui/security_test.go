package tui

import (
	"strings"
	"testing"
)

func TestSecuritySanitizeTerminalTextStripsANSIAndControlChars(t *testing.T) {
	malicious := "\x1b]0;PWNED-TITLE\x07US-Node \x1b[31;1mRED\x1b[0m\x00\x08\x7f\u009b2J\nLine2"
	clean := SanitizeTerminalText(malicious)
	if strings.ContainsRune(clean, '\x1b') {
		t.Fatalf("escape character survived sanitization: %q", clean)
	}
	if strings.ContainsAny(clean, "\x00\x07\x08\x7f\n\r") {
		t.Fatalf("control character survived sanitization: %q", clean)
	}
	if strings.Contains(clean, "PWNED-TITLE") {
		t.Fatalf("OSC title injection payload survived sanitization: %q", clean)
	}
	if !strings.Contains(clean, "US-Node") || !strings.Contains(clean, "RED") || !strings.Contains(clean, "Line2") {
		t.Fatalf("legitimate text lost during sanitization: %q", clean)
	}

	trunc := Truncate(malicious, 40)
	if strings.ContainsRune(trunc, '\x1b') || strings.Contains(trunc, "PWNED-TITLE") {
		t.Fatalf("Truncate failed to sanitize terminal payload: %q", trunc)
	}
}
