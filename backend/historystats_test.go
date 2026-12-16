// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"math/big"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/util"
)

// TestHistoryStats counts each address's history over several calls,
// against each filter's list read whole, then again as the chain grows
// (reading only what's new) and after a reorg takes off the newest
// item counted.
func TestHistoryStats(t *testing.T) {
	c, idx := newIndexedChain(t, 30)
	reads := 0
	reader := func(addr util.Address) func(string) (HistoryPage, error) {
		return func(cursor string) (HistoryPage, error) {
			reads++
			q := histQuery{addr: addr}
			if cursor != "" {
				b, err := parseHistCursor(cursor)
				if err != nil {
					return HistoryPage{}, err
				}
				q.before = b
			}
			return readHistory(c.bc, idx, q, 4)
		}
	}
	// What the lists say, and the LAX they moved, read plainly (no
	// quantum-safe accounts here): to it, from it, mined
	want := func(addr util.Address) HistoryStats {
		me := func(s string) bool { return s != "" && util.HexToAddress(s) == addr }
		list := func(filter string) []HistoryTx {
			items, _ := readQuery(t, c.bc, idx, histQuery{addr: addr, filter: filter}, 100)
			return items
		}
		sum := func(items []HistoryTx, keep func(HistoryTx) bool) string {
			n := new(big.Int)
			for _, it := range items {
				if keep(it) {
					n.Add(n, decimalWei(it.ValueWei))
				}
			}
			return n.String()
		}
		in, out, mined := list("in"), list("out"), list("mined")
		return HistoryStats{
			All:      len(list("")),
			In:       len(in),
			Out:      len(out),
			Mined:    len(mined),
			Failed:   len(list("failed")),
			InWei:    sum(in, func(it HistoryTx) bool { return !it.Failed && me(it.To) }),
			OutWei:   sum(out, func(it HistoryTx) bool { return !it.Failed && me(it.From) && !me(it.To) }),
			MinedWei: sum(mined, func(HistoryTx) bool { return true }),
			Complete: true,
		}
	}
	tallies := map[util.Address]*histStatsTally{}
	count := func(addr util.Address, pages int) (HistoryStats, int) {
		t.Helper()
		for calls := 1; calls < 1000; calls++ {
			tl, stats, err := tallyHistory(tallies[addr], addr, reader(addr), pages)
			if err != nil {
				t.Fatal(err)
			}
			tallies[addr] = tl
			if stats.Complete {
				return stats, calls
			}
		}
		t.Fatal("the count never completes")
		return HistoryStats{}, 0
	}
	addrs := []util.Address{c.a, c.b, c.miner, c.failing, c.token}
	check := func(when string) {
		t.Helper()
		for _, addr := range addrs {
			got, _ := count(addr, 40)
			if w := want(addr); got != w {
				t.Errorf("%s, %s: %+v, want %+v", when, addr.Hex(), got, w)
			}
		}
	}

	// Two pages a call: a long history takes several
	stats, calls := count(c.a, 2)
	if calls < 2 {
		t.Fatalf("A counted in %d call, want several", calls)
	}
	if stats != want(c.a) {
		t.Fatalf("A: %+v, want %+v", stats, want(c.a))
	}
	if stats.In == 0 || stats.Out == 0 || stats.Mined == 0 || stats.Failed == 0 || stats.InWei == "0" || stats.OutWei == "0" {
		t.Fatalf("A has a filter with nothing, the test shows nothing: %+v", stats)
	}
	check("first")

	// The chain grows: only what's new is read
	c.extend(c.bc.CurrentBlock(), 3, 0)
	catchUp(t, idx)
	reads = 0
	if _, calls := count(c.a, 40); calls != 1 || reads > 2 {
		t.Fatalf("grown: %d calls, %d reads, want one call reading the newest", calls, reads)
	}
	check("grown")

	// A heavier fork takes the newest items counted off
	head := c.bc.CurrentBlock().NumberU64()
	c.extend(c.bc.GetBlockByNumber(head-5), 9, 1)
	catchUp(t, idx)
	check("reorg")
}
