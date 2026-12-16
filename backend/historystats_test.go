// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"math/big"
	"reflect"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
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
	// The window's start, for each count and its want
	since := int64(0)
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
		from := func(items []HistoryTx) []HistoryTx {
			return filtered(items, func(it HistoryTx) bool { return it.Timestamp >= since })
		}
		inW, outW, minedW := from(in), from(out), from(mined)
		return HistoryStats{
			Since: HistoryWindow{
				In:       len(inW),
				Out:      len(outW),
				Mined:    len(minedW),
				InWei:    sum(inW, func(it HistoryTx) bool { return !it.Failed && me(it.To) }),
				OutWei:   sum(outW, func(it HistoryTx) bool { return !it.Failed && me(it.From) && !me(it.To) }),
				MinedWei: sum(minedW, func(HistoryTx) bool { return true }),
			},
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
			tl, stats, err := tallyHistory(tallies[addr], addr, reader(addr), pages, since)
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
			got.Moves = nil
			if w := want(addr); !reflect.DeepEqual(got, w) {
				t.Errorf("%s, %s: %+v, want %+v", when, addr.Hex(), got, w)
			}
		}
	}

	// Two pages a call: a long history takes several
	stats, calls := count(c.a, 2)
	stats.Moves = nil
	if calls < 2 {
		t.Fatalf("A counted in %d call, want several", calls)
	}
	if !reflect.DeepEqual(stats, want(c.a)) {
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

	// What each item changed the balance by adds up to the balance, less
	// what the genesis gave: a reward from when it can be spent
	state, err := c.bc.State()
	if err != nil {
		t.Fatal(err)
	}
	head := c.bc.CurrentBlock().NumberU64()
	for _, addr := range []util.Address{c.a, c.b, c.miner} {
		got, _ := count(addr, 40)
		sum := new(big.Int)
		for _, m := range got.Moves {
			if m.MaturesAt == 0 || m.MaturesAt <= head {
				sum.Add(sum, decimalWei(m.NetWei))
			}
		}
		want := new(big.Int).Set(state.GetBalance(addr))
		if g, ok := c.genesis.Alloc[addr]; ok {
			want.Sub(want, g.Balance)
		}
		if sum.Cmp(want) != 0 {
			t.Errorf("%s: its items add up to %s, its balance moved by %s", addr.Hex(), sum, want)
		}
	}

	// From a time on: the items from the middle block's on
	since = int64(c.bc.GetBlockByNumber(c.bc.CurrentBlock().NumberU64() / 2).Time())
	check("since")
	if got, _ := count(c.a, 40); got.Since.In == got.In || got.Since.In == 0 || len(got.Moves) == 0 {
		t.Fatalf("A since the middle: %+v, want some of its items, not all", got.Since)
	}
	since = 0

	// A heavier fork takes the newest items counted off
	head = c.bc.CurrentBlock().NumberU64()
	c.extend(c.bc.GetBlockByNumber(head-5), 9, 1)
	catchUp(t, idx)
	check("reorg")
}

// TestHistoryStatsFromEmpty counts an address while it has no history,
// then again once it has: a tally first finished with nothing in it is
// counted afresh rather than kept at zero.
func TestHistoryStatsFromEmpty(t *testing.T) {
	c, idx := newIndexedChain(t, 4)
	fresh := util.HexToAddress("0x00000000000000000000000000000000000fe5e1")
	read := func(addr util.Address) func(string) (HistoryPage, error) {
		return func(cursor string) (HistoryPage, error) {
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
	tl, stats, err := tallyHistory(nil, fresh, read(fresh), 40, 0)
	if err != nil || !stats.Complete || stats.All != 0 {
		t.Fatalf("empty: %+v, %v", stats, err)
	}
	// Now it's paid: what B sends it in the blocks that follow
	c.extendWith(c.bc.CurrentBlock(), 2, 7, func(k int64, g *validation.BlockGen, call callFn) {
		call(c.keyB, fresh, 1_000, 21_000, nil)
	})
	catchUp(t, idx)
	_, stats, err = tallyHistory(tl, fresh, read(fresh), 40, 0)
	if err != nil {
		t.Fatal(err)
	}
	if stats.All != 2 || stats.In != 2 || stats.InWei != "2000" {
		t.Fatalf("once paid: %+v, want 2 received, 2000 wei", stats)
	}
}
