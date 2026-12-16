// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// SafeMemo makes a memo, which anyone who sends a request can write, safe
// to show (§7.4): line breaks and tabs become spaces, other control
// characters go, and so do the bidirectional overrides, isolates and marks
// that could make one text read as another ("pay 10" shown as "01 yap").
// What is left is NFC-normalised and trimmed. It is shown as plain text,
// never as Markdown or a link.
func SafeMemo(s string) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\n' || r == '\r' || r == '\t':
			b.WriteByte(' ')
		case unicode.IsControl(r), isBidi(r):
		default:
			b.WriteRune(r)
		}
	}
	return strings.TrimSpace(norm.NFC.String(b.String()))
}

// isBidi is whether r is a bidirectional formatting character: the
// embeddings and overrides (U+202A–U+202E), the isolates (U+2066–U+2069),
// and the marks (LRM, RLM, ALM).
func isBidi(r rune) bool {
	return r >= 0x202A && r <= 0x202E || r >= 0x2066 && r <= 0x2069 || r == 0x200E || r == 0x200F || r == 0x061C
}
