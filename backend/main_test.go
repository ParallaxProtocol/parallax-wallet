// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"os"
	"testing"
	"time"
)

// TestMain runs the development chain the tests start as e2e does, a block
// for each transaction at once (devPeriod), rather than every few seconds.
func TestMain(m *testing.M) {
	os.Setenv("PARALLAX_DEV_PERIOD", "0")
	// The test chains' times are their own: deadlines follow them (deadlineIn)
	pqClock = func() time.Time { return time.Time{} }
	os.Exit(m.Run())
}
