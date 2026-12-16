// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"math"
	"math/big"
	"sync"

	"github.com/ParallaxProtocol/parallax/v2/util"
)

// historyStatsPages bounds the pages of history one HistoryStats call
// reads (historyMaxPage items each): a long history is counted over
// several calls, each going on from where the last stopped. Tests lower it.
var historyStatsPages = 40

// HistoryStats is how many items of an account's history each of the
// History page's filters shows, and the LAX they moved: what it received
// (the "in" filter's items), what it sent (the "out" filter's that went
// through, its fees left out) and what it mined. Complete is unset while
// it's still being counted, or while the history index is being built:
// the numbers are then those counted so far.
type HistoryStats struct {
	All      int    `json:"all"`
	In       int    `json:"in"`
	Out      int    `json:"out"`
	Mined    int    `json:"mined"`
	Failed   int    `json:"failed"`
	InWei    string `json:"inWei"`
	OutWei   string `json:"outWei"`
	MinedWei string `json:"minedWei"`
	Complete bool   `json:"complete"`
}

// histStatsTally is an account's stats as they're counted: everything
// from its newest item counted (top) down to the cursor next, the whole
// of it once done.
type histStatsTally struct {
	all, in, out, mined, failed int
	inWei, outWei, minedWei     *big.Int
	top                         *histItemID
	next                        string
	done                        bool
}

// histItemID is where an item is: its block (by hash, so a reorg that
// took it off is told) and its place in it.
type histItemID struct {
	block uint64
	hash  string
	pos   uint64
}

func idOf(it HistoryTx) histItemID {
	pos := uint64(it.Index)
	if it.Kind == "mined" {
		pos = math.MaxUint64 // a block's reward after its transactions, as the history orders them
	}
	return histItemID{block: it.Block, hash: it.BlockHash, pos: pos}
}

// notNewer reports whether an item at a is at or below b in the history.
func (a histItemID) notNewer(b histItemID) bool {
	return a.block < b.block || (a.block == b.block && a.pos <= b.pos)
}

// historyStatsCache keeps each account's tally between calls, by address.
type historyStatsCache struct {
	mu      sync.Mutex
	tallies map[util.Address]*histStatsTally
}

// add counts item it of addr's, as the filters' checks (keepItem) see it.
func (s *histStatsTally) add(it HistoryTx, addr util.Address) {
	s.all++
	if it.Kind == "mined" {
		s.mined++
		s.minedWei.Add(s.minedWei, decimalWei(it.ValueWei))
		return
	}
	in, out := historyDirections(it, addr)
	failed := historyFailed(it)
	if failed {
		s.failed++
	}
	if in && !out {
		s.in++
		s.inWei.Add(s.inWei, receivedWei(it, addr))
	}
	if out {
		s.out++
		if !failed {
			s.outWei.Add(s.outWei, sentWei(it, addr))
		}
	}
}

// receivedWei is the LAX an item brought the account: a quantum-safe
// account's Received, what a payment paid it from inside a call, or the
// transaction's value sent to it.
func receivedWei(it HistoryTx, addr util.Address) *big.Int {
	sum := new(big.Int)
	if it.PQ != nil {
		for _, r := range it.PQ.Received {
			sum.Add(sum, decimalWei(r.ValueWei))
		}
	}
	for _, p := range it.Paid {
		sum.Add(sum, decimalWei(p.ValueWei))
	}
	if it.PQ == nil && !it.Failed && it.To != "" && util.HexToAddress(it.To) == addr {
		sum.Add(sum, decimalWei(it.ValueWei))
	}
	return sum
}

// sentWei is the LAX an item that went through sent from the account: a
// quantum-safe account's payments (its fee reserve's top-ups, which stay
// its own, left out), or the transaction's value sent elsewhere.
func sentWei(it HistoryTx, addr util.Address) *big.Int {
	sum := new(big.Int)
	if it.PQ != nil {
		for _, e := range it.PQ.Executions {
			if !e.Success {
				continue
			}
			for _, c := range e.Calls {
				if c.Role != "feeReserve" {
					sum.Add(sum, decimalWei(c.ValueWei))
				}
			}
		}
		return sum
	}
	toSelf := it.To != "" && util.HexToAddress(it.To) == addr
	if it.From != "" && util.HexToAddress(it.From) == addr && !toSelf {
		sum.Add(sum, decimalWei(it.ValueWei))
	}
	return sum
}

func (s *histStatsTally) view(complete bool) HistoryStats {
	return HistoryStats{
		All:      s.all,
		In:       s.in,
		Out:      s.out,
		Mined:    s.mined,
		Failed:   s.failed,
		InWei:    s.inWei.String(),
		OutWei:   s.outWei.String(),
		MinedWei: s.minedWei.String(),
		Complete: complete && s.done,
	}
}

func newTally() *histStatsTally {
	return &histStatsTally{inWei: new(big.Int), outWei: new(big.Int), minedWei: new(big.Int)}
}

// HistoryStats counts one wallet account's history by the History page's
// filters, reading it as the page does (the same items, decorated as they
// are), so the numbers are the lists'. What was counted is kept: a call
// reads only the items newer than those counted before, then goes on
// down from where the last stopped, for at most historyStatsPages pages.
// A reorg that took off the newest item counted has it counted afresh.
func (w *Wallet) HistoryStats(address string) (HistoryStats, error) {
	if err := w.requireOpen(); err != nil {
		return HistoryStats{}, err
	}
	addr, pqa, err := w.historyAccount(address)
	if err != nil {
		return HistoryStats{}, err
	}
	read := func(cursor string) (HistoryPage, error) {
		page, err := w.node.accountHistoryN(HistoryQuery{Address: addr.Hex(), Cursor: cursor}, historyMaxPage)
		if err == nil && pqa != nil {
			// A batch a relay service submitted has its calls from the wallet's record
			w.decoratePQHistory(*pqa, page.Transactions)
		}
		return page, err
	}

	c := &w.histStats
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.tallies == nil {
		c.tallies = map[util.Address]*histStatsTally{}
	}
	t, stats, err := tallyHistory(c.tallies[addr], addr, read, historyStatsPages)
	if err != nil {
		return HistoryStats{}, err
	}
	if t == nil {
		delete(c.tallies, addr)
	} else {
		c.tallies[addr] = t
	}
	return stats, nil
}

// tallyHistory goes on with t, addr's tally so far (nil for none), reading
// its history by read for at most pages pages: the items newer than those
// counted, then on down. The tally it returns is the one to keep, nil when
// there's none to (the index still being built).
func tallyHistory(t *histStatsTally, addr util.Address, read func(cursor string) (HistoryPage, error), pages int) (*histStatsTally, HistoryStats, error) {
	budget := pages

	// What's come since: the items newer than the newest counted
	if t != nil && t.top != nil {
		var fresh []HistoryTx
		found := false
		cursor := ""
	newer:
		for budget > 0 {
			page, err := read(cursor)
			if err != nil {
				return t, HistoryStats{}, err
			}
			budget--
			if !page.Complete {
				// The index is being built again (a resync): start over once it is
				return nil, newTally().view(false), nil
			}
			for _, it := range page.Transactions {
				id := idOf(it)
				if id.notNewer(*t.top) {
					found = id == *t.top
					break newer
				}
				fresh = append(fresh, it)
			}
			if page.Next == "" {
				break
			}
			cursor = page.Next
		}
		if !found {
			// The newest counted is gone (a reorg), or too much came to read now: afresh
			t = nil
		} else {
			for _, it := range fresh {
				t.add(it, addr)
			}
			if len(fresh) > 0 {
				id := idOf(fresh[0])
				t.top = &id
			}
		}
	}
	if t == nil {
		t = newTally()
	}

	// Then on down from where the count stopped
	for !t.done && budget > 0 {
		page, err := read(t.next)
		if err != nil {
			return t, HistoryStats{}, err
		}
		budget--
		if !page.Complete {
			// Only the newest blocks can be read until the index is built: not kept
			return nil, newTally().view(false), nil
		}
		if t.top == nil && t.next == "" && len(page.Transactions) > 0 {
			id := idOf(page.Transactions[0])
			t.top = &id
		}
		for _, it := range page.Transactions {
			t.add(it, addr)
		}
		t.next = page.Next
		t.done = page.Next == ""
	}
	return t, t.view(true), nil
}
