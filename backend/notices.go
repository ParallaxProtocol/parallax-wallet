// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"path/filepath"
	"unicode/utf8"
)

// The notifications that need the user, kept across restarts (B11): a
// failed send, the node stopped for want of disk space, and those to
// come for quantum-safe accounts. They say what moved where, so they are
// sealed with the rest of the wallet's data, and read only while it's
// unlocked; the frontend keeps the rest only while the app runs.

// Notice is one kept notification, as the frontend shows it.
type Notice struct {
	Kind  string `json:"kind"`
	Title string `json:"title"`
	Body  string `json:"body"`
	Link  string `json:"link,omitempty"`
	At    int64  `json:"at"` // unix milliseconds
	Read  bool   `json:"read"`
}

// Bounds on what's kept.
const (
	maxNotices     = 50
	maxNoticeKind  = 32
	maxNoticeTitle = 200
	maxNoticeBody  = 1000
	maxNoticeLink  = 300
)

var ErrNoticesInvalid = errors.New("wallet: not a valid list of notifications")

func (w *Wallet) noticesPath() string { return filepath.Join(filepath.Dir(w.dir), sealedNotices) }

// Notices are the kept notifications, newest first.
func (w *Wallet) Notices() ([]Notice, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	var list []Notice
	damaged, err := w.readSealedOrRecover(w.noticesPath(), sealedNotices, &list)
	if damaged {
		w.noteDamaged("notices")
	}
	if err != nil {
		return nil, err
	}
	if list == nil {
		list = []Notice{}
	}
	return list, nil
}

// SaveNotices keeps list in place of what was kept.
func (w *Wallet) SaveNotices(list []Notice) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	if len(list) > maxNotices {
		return ErrNoticesInvalid
	}
	for _, n := range list {
		if n.Kind == "" || len(n.Kind) > maxNoticeKind || len(n.Title) > maxNoticeTitle ||
			len(n.Body) > maxNoticeBody || len(n.Link) > maxNoticeLink || n.At < 0 ||
			!utf8.ValidString(n.Title) || !utf8.ValidString(n.Body) || !utf8.ValidString(n.Link) {
			return ErrNoticesInvalid
		}
	}
	if list == nil {
		list = []Notice{}
	}
	w.pendMu.Lock()
	defer w.pendMu.Unlock()
	return w.WriteSealed(w.noticesPath(), sealedNotices, list)
}
