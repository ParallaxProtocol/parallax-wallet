// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"math/big"
	"testing"
	"time"
)

func gwei(n int64) *big.Int { return new(big.Int).Mul(big.NewInt(n), big.NewInt(1e9)) }

func TestPolicyPrice(t *testing.T) {
	b := gwei(1)
	got, err := PolicyPrice(b)
	if err != nil || got.Cmp(gwei(1)) != 0 {
		t.Fatalf("1 gwei → %v, %v", got, err)
	}
	got.Add(got, gwei(1))
	if b.Cmp(gwei(1)) != 0 {
		t.Fatal("base aliased")
	}
	if _, err := PolicyPrice(nil); err == nil {
		t.Fatal("nil base accepted")
	}
	if _, err := PolicyPrice(big.NewInt(0)); err == nil {
		t.Fatal("zero base accepted")
	}
}

func TestIntentMaxGasPrice(t *testing.T) {
	if got := IntentMaxGasPrice(gwei(1), nil); got.Cmp(big.NewInt(1.25e9)) != 0 {
		t.Fatalf("1 gwei → %v", got)
	}
	if got := IntentMaxGasPrice(big.NewInt(3), nil); got.Int64() != 4 { // 3.75 rounds up
		t.Fatalf("3 wei → %v", got)
	}
	if got := IntentMaxGasPrice(gwei(10), gwei(11)); got.Cmp(gwei(11)) != 0 {
		t.Fatalf("ceiling ignored: %v", got)
	}
	if got, ok := RelayerMaxGasPrice(big.NewInt(1.25e9), gwei(1)); !ok || got.Cmp(big.NewInt(1.25e9)) != 0 {
		t.Fatal("quote at the cap refused")
	}
	if _, ok := RelayerMaxGasPrice(big.NewInt(1.25e9+1), gwei(1)); ok {
		t.Fatal("quote over the cap accepted")
	}
	if _, ok := RelayerMaxGasPrice(big.NewInt(0), gwei(1)); ok {
		t.Fatal("zero quote accepted")
	}
	r := big.NewInt(1000)
	if !RelayerFeeAllowed(big.NewInt(250), r) || RelayerFeeAllowed(big.NewInt(251), r) || RelayerFeeAllowed(big.NewInt(-1), r) {
		t.Fatal("25% fee cap")
	}
}

func TestMedianTimePast(t *testing.T) {
	// Timestamps going backwards still give the consensus median.
	ts := []uint64{100, 90, 130, 80, 120, 110, 70, 140, 60, 150, 50, 999}
	if got := MedianTimePast(ts); got != 100 { // first 11 sorted: 50..150 → 6th = 100
		t.Fatalf("MTP = %d", got)
	}
	if MedianTimePast([]uint64{5}) != 5 || MedianTimePast([]uint64{5, 9}) != 9 || MedianTimePast(nil) != 0 {
		t.Fatal("short windows")
	}
	if ts[0] != 100 || ts[1] != 90 {
		t.Fatal("input reordered")
	}
}

func TestFinality(t *testing.T) {
	if Confirmations(10, 10) != 1 || Confirmations(11, 10) != 0 || Confirmations(10, 21) != 12 {
		t.Fatal("confirmations")
	}
	if IsFinal(10, 20, 12) || !IsFinal(10, 21, 12) {
		t.Fatal("N = 12")
	}
	if IsFinal(10, 11, 3) || !IsFinal(10, 12, 3) {
		t.Fatal("N = 3")
	}
	if _, ok := ExpiryCheckHeight(10, 12); ok {
		t.Fatal("check height on a chain shorter than N")
	}
	if h, ok := ExpiryCheckHeight(11, 12); !ok || h != 0 {
		t.Fatalf("head 11 → %d %v", h, ok)
	}
	for _, n := range []uint64{1, DefaultConfirmations, 12} {
		if h, _ := ExpiryCheckHeight(100, n); !IsFinal(h, 100, n) || IsFinal(h+1, 100, n) {
			t.Fatalf("N = %d: check height isn't the newest final block", n)
		}
	}
	if IntentExpired(1000, 1000) || !IntentExpired(1000, 1001) {
		t.Fatal("expiry needs MTP strictly past the deadline")
	}
}

func TestRelayerTiming(t *testing.T) {
	if RelayerDeadlineMargin != 84*time.Minute+24*time.Second {
		t.Fatalf("margin = %v", RelayerDeadlineMargin)
	}
	now := time.Unix(1_000_000, 0)
	if !RelayerAccepts(uint64(now.Add(RelayerDeadlineMargin).Unix()), now) {
		t.Fatal("exactly at the margin refused")
	}
	if RelayerAccepts(uint64(now.Add(RelayerDeadlineMargin-time.Second).Unix()), now) {
		t.Fatal("inside the margin accepted")
	}
	// The open-intent deadline outlasts handing off through three relayers.
	if DeadlineOpen <= 3*HandoffBlocks*P90BlockTime+RelayerDeadlineMargin {
		t.Fatal("open-intent deadline too short for hand-offs")
	}
}

// TestOpenDeadline: an open intent lasts long enough to be handed through
// every relay service, HandoffBlocks each at the P90 block time, before
// the last refuses it near its deadline; never under 6 hours or over 24.
func TestOpenDeadline(t *testing.T) {
	if OpenDeadline(0) != DeadlineOpen || OpenDeadline(1) != DeadlineOpen {
		t.Fatalf("one service: %v", OpenDeadline(1))
	}
	for _, n := range []int{4, 8} {
		d := OpenDeadline(n)
		if need := time.Duration(n)*HandoffBlocks*P90BlockTime + RelayerDeadlineMargin; d < need || d > DeadlinePinned {
			t.Fatalf("%d services: %v, need %v", n, d, need)
		}
	}
	if OpenDeadline(100) != DeadlinePinned {
		t.Fatal("not capped at the pinned deadline")
	}
}
