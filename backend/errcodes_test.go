// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"testing"
)

// TestErrorCodesAreTranslated: each code is a key of the English
// strings, so the frontend can say it; a renamed key or a code mistyped
// fails here rather than show the user a bare key.
func TestErrorCodesAreTranslated(t *testing.T) {
	src, err := os.ReadFile("../frontend/src/i18n/translations.ts")
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^\s*"([^"]+)":`).FindAllSubmatch(src, -1) {
		keys[string(m[1])] = true
	}
	seen := map[error]bool{}
	for _, c := range errorCodes {
		if !keys[c.code] {
			t.Errorf("%v: code %q isn't a translation key", c.err, c.code)
		}
		if seen[c.err] {
			t.Errorf("%v listed twice", c.err)
		}
		seen[c.err] = true
	}
}

func TestErrorCode(t *testing.T) {
	if got := ErrorCode(ErrLocked); got != "wallet.err.locked" {
		t.Fatalf("ErrLocked = %q", got)
	}
	// Wrapped, it keeps its code, as the frontend's message map could not
	wrapped := fmt.Errorf("wallet: the send couldn't be kept: %w", ErrLocked)
	if got := ErrorCode(wrapped); got != "wallet.err.locked" {
		t.Fatalf("wrapped ErrLocked = %q", got)
	}
	if got := ErrorCode(ErrRequote); got != "wallet.err.requote" {
		t.Fatalf("ErrRequote = %q", got)
	}
	if ErrorCode(errors.New("something else")) != "" || ErrorCode(nil) != "" {
		t.Fatal("a code for an error without one")
	}
}
