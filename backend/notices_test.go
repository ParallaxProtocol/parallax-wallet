// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"os"
	"strings"
	"testing"
)

func TestNoticesKept(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	if got, err := w.Notices(); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("Notices before any = %v, %v; want empty", got, err)
	}
	want := []Notice{
		{Kind: "failed", Title: "Send failed", Body: "5 LAX to Bob", Link: "/history?tx=0x1", At: 1_765_000_000_000},
		{Kind: "lowdisk", Title: "Low disk", Body: "The node stopped", At: 1_764_000_000_000, Read: true},
	}
	if err := w.SaveNotices(want); err != nil {
		t.Fatal(err)
	}
	got, err := w.Notices()
	if err != nil || len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("Notices = %+v, %v", got, err)
	}
	// Sealed: what they say isn't on disk in the clear
	raw, _ := os.ReadFile(w.noticesPath())
	if strings.Contains(string(raw), "Bob") {
		t.Fatal("the notifications are in the clear")
	}
	for name, bad := range map[string][]Notice{
		"too many":   make([]Notice, maxNotices+1),
		"no kind":    {{Title: "x"}},
		"long body":  {{Kind: "failed", Body: strings.Repeat("b", maxNoticeBody+1)}},
		"long title": {{Kind: "failed", Title: strings.Repeat("t", maxNoticeTitle+1)}},
		"bad utf8":   {{Kind: "failed", Body: "\xff"}},
		"negative":   {{Kind: "failed", At: -1}},
	} {
		if err := w.SaveNotices(bad); !errors.Is(err, ErrNoticesInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := w.SaveNotices(nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.Notices(); len(got) != 0 {
		t.Fatal("cleared notifications came back")
	}
	w.Lock()
	if _, err := w.Notices(); !errors.Is(err, ErrLocked) {
		t.Fatalf("Notices while locked = %v", err)
	}
	if err := w.SaveNotices(want); !errors.Is(err, ErrLocked) {
		t.Fatalf("SaveNotices while locked = %v", err)
	}
}
