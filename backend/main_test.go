// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"os"
	"testing"
)

// TestMain runs the development chain the tests start as e2e does, a block
// for each transaction at once (devPeriod), rather than every few seconds.
func TestMain(m *testing.M) {
	os.Setenv("PARALLAX_DEV_PERIOD", "0")
	os.Exit(m.Run())
}
