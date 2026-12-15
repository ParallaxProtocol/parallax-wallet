// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"runtime"
	"sort"
	"sync"
	"time"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/dbstore"
	"github.com/ParallaxProtocol/parallax/v2/dbstore/leveldb"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
	"github.com/ParallaxProtocol/parallax/v2/validation/rawdb"
)

// The history index lists, for every address on the chain, the
// transactions sent from or to it, those it emitted an event in (a
// quantum-safe account's Executed, Received and Refunded, docs/virtual-sphincsplus-spec.md
// §19.2), those that moved a token to or from it, and the blocks it mined, so an account's
// whole history reads in a few lookups instead of a walk of the chain. It
// indexes every address, not only the wallet's: it says nothing of which
// accounts are the user's, it builds while the wallet is locked, and an
// account added or imported has its history at once, with no rescan.
//
// It is the node's, kept in its own database in the node's data folder
// (the chain is what it's built from), and follows the chain head: blocks
// as they arrive, the blocks a snap sync downloads, and back again over a
// reorg, by the undo record each recent block leaves. Its tip is written
// in the same batch as the entries it covers, so a crash loses at most
// the last batch, never the index's consistency.
//
// Keys:
//
//	"v"                         → version (uint64)
//	"g"                         → the genesis hash it was built on
//	"t"                         → tip: number (8) + hash (32), the last block indexed
//	"c"                         → the quantum-safe account code hashes (32 each) the entries were checked against; none: unchecked
//	"a" + addr + ^num + ^pos    → roles (1 byte, failed among them), newest first in key order
//	"k" + addr + token + ^num + ^pos → how addr used token itself there (1 byte: useSent, useRan)
//	"u" + num                   → undo: hash (32) + parent (32) + entries (4) + (addr + pos)… + (addr + token + pos)…
//	"m" + num                   → hash (32): a block indexed without its receipts, to index again once they're there
//
// pos is the transaction's index in the block, or posMined for the
// block's reward.

// historyDir is the index's folder in the node's instance directory,
// beside its chaindata.
const historyDir = "history"

const (
	// historyVersion is the index's format: one built by another is built
	// again. 2 marks the transactions that failed; 3 adds the addresses
	// that emitted an event and those a token moved to or from; 4 those a
	// quantum-safe account's payment paid LAX from inside its call; 5 the
	// tokens each address used itself (usedToken), a quantum-safe
	// account's through its intents among them; 6 counts an account's
	// intent only when sent to it directly and known genuine (blockUses).
	historyVersion = 6

	// historyStepBlocks is how many blocks one step reads and commits,
	// between which the indexer sees the head move and its stop.
	historyStepBlocks = 512

	// historyPoll is how often the indexer looks for blocks no head event
	// announces (a snap sync's)
	historyPoll = 5 * time.Second

	// historyRetry is how long it waits after a failure before trying again
	historyRetry = 30 * time.Second
)

// historyUndoDepth is how deep a reorg the index unwinds; a deeper one
// (far past what proof of work ever sees) has it built again. Tests
// lower it.
var historyUndoDepth uint64 = 4096

// historyLiveBlocks bounds the blocks a query reads straight from the
// chain, beyond the index's tip: while the index is built from scratch
// the newest are shown from these. Tests lower it.
var historyLiveBlocks uint64 = 1008

// posMined is the position of a block's reward among its entries: after
// every transaction, so first in the newest-first order.
const posMined = math.MaxUint32

// The roles an address plays in an entry, and whether its transaction
// failed. A failed transaction emits nothing, so the roles from its
// receipt's logs are only ever of transactions that succeeded.
const (
	roleFrom byte = 1 << iota
	roleTo
	roleMiner
	roleFailed
	roleEmitter  // it emitted an event
	roleTokenIn  // a token moved to it (Transfer, TransferSingle, TransferBatch)
	roleTokenOut // a token moved from it
	rolePaid     // a quantum-safe account's payment paid it LAX (historyPaid)
)

// The token events whose parties the index records: ERC-20 and ERC-721
// Transfer (from and to in topics 1 and 2), ERC-1155 TransferSingle and
// TransferBatch (in topics 2 and 3, after the operator).
var (
	topicTransfer       = crypto.Keccak256Hash([]byte("Transfer(address,address,uint256)"))
	topicTransferSingle = crypto.Keccak256Hash([]byte("TransferSingle(address,address,address,uint256,uint256)"))
	topicTransferBatch  = crypto.Keccak256Hash([]byte("TransferBatch(address,address,address,uint256[],uint256[])"))
)

// tokenParties is who a log moved a token from and to, if it's a token
// transfer; the zero address (a mint or a burn) is no one.
func tokenParties(l *types.Log) (from, to util.Address, ok bool) {
	if len(l.Topics) == 0 {
		return
	}
	switch t := l.Topics; {
	case t[0] == topicTransfer && (len(t) == 3 || len(t) == 4):
		return util.BytesToAddress(t[1].Bytes()), util.BytesToAddress(t[2].Bytes()), true
	case (t[0] == topicTransferSingle || t[0] == topicTransferBatch) && len(t) == 4:
		return util.BytesToAddress(t[2].Bytes()), util.BytesToAddress(t[3].Bytes()), true
	}
	return
}

var (
	histKeyVersion = []byte("v")
	histKeyGenesis = []byte("g")
	histKeyTip     = []byte("t")
	histKeyCodes   = []byte("c")
	histPrefixAddr = []byte("a")
	histPrefixUse  = []byte("k")
	histPrefixUndo = []byte("u")
	histPrefixBare = []byte("m")
)

// errHistoryClosed answers a call on an index that was closed.
var errHistoryClosed = errors.New("history: the index is closed")

// histTip is the last block indexed.
type histTip struct {
	num  uint64
	hash util.Hash
}

// histEntry is one address's part in one block.
type histEntry struct {
	addr  util.Address
	pos   uint32
	roles byte
}

// blockEntries lists the addresses block involves: each transaction's
// sender and recipient, and the miner its reward goes to. An address
// that both sent and received a transaction has one entry for it. With
// the block's receipts, a failed transaction's entries say so, and each
// address that emitted an event in a transaction, or that a token moved
// to or from, or that a genuine quantum-safe account's payment paid
// (accounts tells them, executedCalls), has an entry for it too.
func blockEntries(block *types.Block, signer types.Signer, receipts types.Receipts, accounts *pqAccountCheck) []histEntry {
	var out []histEntry
	// The entries at the position being added, by address
	at := map[util.Address]int{}
	atPos, started := uint32(0), false
	add := func(addr util.Address, pos uint32, role byte) {
		if !started || pos != atPos {
			clear(at)
			atPos, started = pos, true
		}
		if i, ok := at[addr]; ok {
			out[i].roles |= role
			return
		}
		at[addr] = len(out)
		out = append(out, histEntry{addr: addr, pos: pos, roles: role})
	}
	txs := block.Transactions()
	if len(receipts) != len(txs) {
		receipts = nil
	}
	for i, tx := range txs {
		var failed byte
		if receipts != nil && receipts[i].Status == types.ReceiptStatusFailed {
			failed = roleFailed
		}
		if from, err := types.Sender(signer, tx); err == nil {
			add(from, uint32(i), roleFrom|failed)
		}
		if to := tx.To(); to != nil {
			add(*to, uint32(i), roleTo|failed)
		}
		if receipts == nil {
			continue
		}
		// LAX a quantum-safe account paid from inside its call: no
		// transaction or event names the payee
		if acct, calls := executedCalls(tx, receipts[i].Logs, accounts); calls != nil {
			for _, c := range calls {
				if c.Value != nil && c.Value.Sign() > 0 && c.Target != acct {
					add(c.Target, uint32(i), rolePaid)
				}
			}
		}
		for _, l := range receipts[i].Logs {
			add(l.Address, uint32(i), roleEmitter)
			if from, to, ok := tokenParties(l); ok {
				if from != (util.Address{}) {
					add(from, uint32(i), roleTokenOut)
				}
				if to != (util.Address{}) {
					add(to, uint32(i), roleTokenIn)
				}
			}
		}
	}
	if block.NumberU64() > 0 {
		add(block.Coinbase(), posMined, roleMiner)
	}
	return out
}

// How an address used a token itself (usedToken): it sent the transaction
// that called it or that it emitted an event in (a swap through a router),
// or, a quantum-safe account, it ran an intent of its own there, sent to
// it directly.
const (
	useSent byte = 1 << iota
	useRan
)

// histUse is a token an address used itself in a transaction: token is
// any contract, the ones that emit token events among them.
type histUse struct {
	addr, token util.Address
	pos         uint32
	how         byte
}

// blockUses lists the tokens each address used itself in block's
// transactions: the contract a transaction's sender called, and every
// contract that emitted an event in it; and, for a quantum-safe account
// that ran an intent of its own in one, its calls' targets and every
// contract that emitted an event there. An intent counts only as
// executedCalls reads one: the transaction is execute on the account
// itself, with Executed's nonce and digest those of the intent in its
// input; and only when accounts knows the account genuine by the strict
// check (known), whether accounts is lenient or not. An intent run inside
// another contract's call doesn't count: whoever wraps it (anyone may
// front-run it so) could emit a spam token's Transfer in the same
// transaction and have the account use that token for good. So it is at
// most one account a transaction, the one it is sent to, and the uses
// grow with the transaction's logs and calls, not their product. Without
// the block's receipts, only the contracts called.
func blockUses(block *types.Block, signer types.Signer, receipts types.Receipts, accounts *pqAccountCheck) []histUse {
	txs := block.Transactions()
	if len(receipts) != len(txs) {
		receipts = nil
	}
	var out []histUse
	at := map[[2]util.Address]int{}
	for i, tx := range txs {
		pos := uint32(i)
		clear(at)
		use := func(addr, token util.Address, how byte) {
			if addr == token {
				return
			}
			k := [2]util.Address{addr, token}
			if j, ok := at[k]; ok {
				out[j].how |= how
				return
			}
			at[k] = len(out)
			out = append(out, histUse{addr: addr, token: token, pos: pos, how: how})
		}
		var logs []*types.Log
		if receipts != nil {
			logs = receipts[i].Logs
		}
		if from, err := types.Sender(signer, tx); err == nil {
			if to := tx.To(); to != nil && len(tx.Data()) > 0 {
				use(from, *to, useSent)
			}
			for _, l := range logs {
				use(from, l.Address, useSent)
			}
		}
		if logs == nil {
			continue
		}
		if acct, calls := executedCalls(tx, logs, accounts); acct != (util.Address{}) && accounts.known(acct) {
			for _, l := range logs {
				use(acct, l.Address, useRan)
			}
			for _, c := range calls {
				use(acct, c.Target, useRan)
			}
		}
	}
	return out
}

func histUsePrefix(addr, token util.Address) []byte {
	return append(append(append([]byte{}, histPrefixUse...), addr.Bytes()...), token.Bytes()...)
}

func histUseKey(u histUse, num uint64) []byte {
	return append(histUsePrefix(u.addr, u.token), histPosition(num, u.pos)...)
}

func histAddrPrefix(addr util.Address) []byte {
	return append(append([]byte{}, histPrefixAddr...), addr.Bytes()...)
}

// histPosition is where an entry sorts: inverted, so the newest come first.
func histPosition(num uint64, pos uint32) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint64(b, ^num)
	binary.BigEndian.PutUint32(b[8:], ^pos)
	return b
}

func histEntryKey(addr util.Address, num uint64, pos uint32) []byte {
	return append(histAddrPrefix(addr), histPosition(num, pos)...)
}

// parseHistEntryKey reads the block and position back from an entry's key.
func parseHistEntryKey(key []byte) (num uint64, pos uint32, ok bool) {
	if len(key) != 1+util.AddressLength+12 {
		return 0, 0, false
	}
	p := key[1+util.AddressLength:]
	return ^binary.BigEndian.Uint64(p), ^binary.BigEndian.Uint32(p[8:]), true
}

func histUndoKey(num uint64) []byte {
	k := append([]byte{}, histPrefixUndo...)
	return binary.BigEndian.AppendUint64(k, num)
}

// histBareKey marks block num as indexed without its receipts, or without
// being able to tell a quantum-safe account in it for genuine (load).
func histBareKey(num uint64) []byte {
	k := append([]byte{}, histPrefixBare...)
	return binary.BigEndian.AppendUint64(k, num)
}

// encodeHistCodes and decodeHistCodes write and read a set of code hashes.
func encodeHistCodes(codes map[util.Hash]bool) []byte {
	list := make([]util.Hash, 0, len(codes))
	for c := range codes {
		list = append(list, c)
	}
	sort.Slice(list, func(i, j int) bool { return bytes.Compare(list[i][:], list[j][:]) < 0 })
	b := make([]byte, 0, len(list)*util.HashLength)
	for _, c := range list {
		b = append(b, c.Bytes()...)
	}
	return b
}

func decodeHistCodes(b []byte) (map[util.Hash]bool, bool) {
	if len(b)%util.HashLength != 0 {
		return nil, false
	}
	out := map[util.Hash]bool{}
	for ; len(b) > 0; b = b[util.HashLength:] {
		out[util.BytesToHash(b[:util.HashLength])] = true
	}
	return out, true
}

func encodeHistTip(t histTip) []byte {
	return append(binary.BigEndian.AppendUint64(nil, t.num), t.hash.Bytes()...)
}

func decodeHistTip(b []byte) (histTip, bool) {
	if len(b) != 8+util.HashLength {
		return histTip{}, false
	}
	return histTip{num: binary.BigEndian.Uint64(b), hash: util.BytesToHash(b[8:])}, true
}

// histUndo is what a block added, to take it out again over a reorg.
type histUndo struct {
	hash, parent util.Hash
	entries      []histEntry // roles aren't kept
	uses         []histUse   // nor how
}

// mergeUndoEntries is what an undo record lists of a block indexed again
// (repair): what it listed, and what's new. Roles aren't kept.
func mergeUndoEntries(had, now []histEntry) []histEntry {
	type key struct {
		addr util.Address
		pos  uint32
	}
	seen := make(map[key]bool, len(had))
	out := append([]histEntry(nil), had...)
	for _, e := range had {
		seen[key{e.addr, e.pos}] = true
	}
	for _, e := range now {
		if k := (key{e.addr, e.pos}); !seen[k] {
			seen[k] = true
			out = append(out, e)
		}
	}
	return out
}

// mergeUndoUses is mergeUndoEntries for uses. How isn't kept.
func mergeUndoUses(had, now []histUse) []histUse {
	type key struct {
		addr, token util.Address
		pos         uint32
	}
	seen := make(map[key]bool, len(had))
	out := append([]histUse(nil), had...)
	for _, u := range had {
		seen[key{u.addr, u.token, u.pos}] = true
	}
	for _, u := range now {
		if k := (key{u.addr, u.token, u.pos}); !seen[k] {
			seen[k] = true
			out = append(out, u)
		}
	}
	return out
}

const (
	histUndoEntryLen = util.AddressLength + 4
	histUndoUseLen   = 2*util.AddressLength + 4
)

func encodeHistUndo(u histUndo) []byte {
	b := make([]byte, 0, 2*util.HashLength+4+len(u.entries)*histUndoEntryLen+len(u.uses)*histUndoUseLen)
	b = append(b, u.hash.Bytes()...)
	b = append(b, u.parent.Bytes()...)
	b = binary.BigEndian.AppendUint32(b, uint32(len(u.entries)))
	for _, e := range u.entries {
		b = append(b, e.addr.Bytes()...)
		b = binary.BigEndian.AppendUint32(b, e.pos)
	}
	for _, e := range u.uses {
		b = append(b, e.addr.Bytes()...)
		b = append(b, e.token.Bytes()...)
		b = binary.BigEndian.AppendUint32(b, e.pos)
	}
	return b
}

func decodeHistUndo(b []byte) (histUndo, bool) {
	const head = 2*util.HashLength + 4
	if len(b) < head {
		return histUndo{}, false
	}
	n := uint64(binary.BigEndian.Uint32(b[2*util.HashLength:]))
	if uint64(len(b)-head) < n*histUndoEntryLen || (uint64(len(b)-head)-n*histUndoEntryLen)%histUndoUseLen != 0 {
		return histUndo{}, false
	}
	u := histUndo{hash: util.BytesToHash(b[:32]), parent: util.BytesToHash(b[32:64])}
	p := b[head:]
	for range n {
		u.entries = append(u.entries, histEntry{
			addr: util.BytesToAddress(p[:util.AddressLength]),
			pos:  binary.BigEndian.Uint32(p[util.AddressLength:histUndoEntryLen]),
		})
		p = p[histUndoEntryLen:]
	}
	for ; len(p) > 0; p = p[histUndoUseLen:] {
		u.uses = append(u.uses, histUse{
			addr:  util.BytesToAddress(p[:util.AddressLength]),
			token: util.BytesToAddress(p[util.AddressLength : 2*util.AddressLength]),
			pos:   binary.BigEndian.Uint32(p[2*util.AddressLength : histUndoUseLen]),
		})
	}
	return u, true
}

// historyHead is the newest block whose body the chain holds: the head, or
// further on while a snap sync downloads the blocks ahead of its state.
func historyHead(bc interface {
	CurrentBlock() *types.Block
	CurrentFastBlock() *types.Block
}) uint64 {
	var n uint64
	if b := bc.CurrentBlock(); b != nil {
		n = b.NumberU64()
	}
	if b := bc.CurrentFastBlock(); b != nil && b.NumberU64() > n {
		n = b.NumberU64()
	}
	return n
}

// historyIndex is the index: its database, the chain it follows, and the
// goroutine that keeps it up to date (run, from start to Close).
type historyIndex struct {
	db      dbstore.KeyValueStore
	chain   dbstore.Reader // the chain's database, read directly
	bc      *validation.BlockChain
	genesis util.Hash
	// codes are the genuine quantum-safe accounts' code hashes on the
	// chain (pqAccountCodes): only their payments' payees are listed
	codes map[util.Hash]bool

	// Where repair goes on from, and since when it has looked for each
	// marked block's receipts: run's alone (step)
	repairFrom  uint64
	repairLooks map[uint64]repairLook

	mu      sync.RWMutex
	tip     histTip
	started bool // run was started
	closing bool // Close was called: run won't be

	quit      chan struct{}
	done      chan struct{} // closed as run returns
	closeOnce sync.Once
}

// openHistoryIndex opens the index kept in dir for the chain bc reads
// from chainDB, making it afresh when it's missing, damaged beyond
// repair, of another format or another chain's. It doesn't start
// following the chain: start does.
func openHistoryIndex(dir string, bc *validation.BlockChain, chainDB dbstore.Reader) (*historyIndex, error) {
	genesis := bc.Genesis().Hash()
	db, err := openHistoryDB(dir)
	if err != nil {
		// Damaged beyond leveldb's own recovery: it's only derived data
		logging.Warn("Rebuilding the history index", "reason", err)
		if rerr := os.RemoveAll(dir); rerr != nil {
			return nil, fmt.Errorf("history: %w", err)
		}
		if db, err = openHistoryDB(dir); err != nil {
			return nil, fmt.Errorf("history: %w", err)
		}
	}
	h := &historyIndex{db: db, chain: chainDB, bc: bc, genesis: genesis, quit: make(chan struct{}), done: make(chan struct{}),
		codes: pqAccountCodes(nil, bc.Config().ChainID.Uint64())}
	if reason := h.mismatch(); reason != "" {
		logging.Info("Building the history index", "reason", reason)
		if err := h.clear(); err != nil {
			db.Close()
			return nil, fmt.Errorf("history: %w", err)
		}
	} else if err := db.Put(histKeyCodes, encodeHistCodes(h.codes)); err != nil {
		// From here on, the entries are checked against these
		db.Close()
		return nil, fmt.Errorf("history: %w", err)
	}
	raw, _ := db.Get(histKeyTip)
	tip, ok := decodeHistTip(raw)
	if !ok {
		db.Close()
		return nil, errors.New("history: the index has no tip")
	}
	h.tip = tip
	return h, nil
}

func openHistoryDB(dir string) (dbstore.KeyValueStore, error) {
	return leveldb.New(dir, 16, 16, "gui/history/", false)
}

// mismatch says why the index can't be used as it is, empty when it can.
func (h *historyIndex) mismatch() string {
	v, err := h.db.Get(histKeyVersion)
	if err != nil {
		return "new"
	}
	if len(v) != 8 || binary.BigEndian.Uint64(v) != historyVersion {
		return "format"
	}
	if g, err := h.db.Get(histKeyGenesis); err != nil || !bytes.Equal(g, h.genesis.Bytes()) {
		return "chain"
	}
	if raw, err := h.db.Get(histKeyTip); err != nil {
		return "tip"
	} else if _, ok := decodeHistTip(raw); !ok {
		return "tip"
	}
	// Built checking quantum-safe accounts against other code than is
	// listed now: a payee of an account listed since may be missing. One
	// built checking none, or more, holds every entry it should.
	if raw, err := h.db.Get(histKeyCodes); err == nil && len(raw) > 0 {
		built, ok := decodeHistCodes(raw)
		if !ok {
			return "accounts"
		}
		for c := range h.codes {
			if !built[c] {
				return "accounts"
			}
		}
	}
	return ""
}

// clear empties the index down to the genesis block, to build it again.
func (h *historyIndex) clear() error {
	it := h.db.NewIterator(nil, nil)
	defer it.Release()
	batch := h.db.NewBatch()
	for it.Next() {
		if err := batch.Delete(append([]byte{}, it.Key()...)); err != nil {
			return err
		}
		if batch.ValueSize() >= dbstore.IdealBatchSize {
			if err := batch.Write(); err != nil {
				return err
			}
			batch.Reset()
		}
	}
	if err := it.Error(); err != nil {
		return err
	}
	tip := histTip{num: 0, hash: h.genesis}
	if err := batch.Put(histKeyVersion, binary.BigEndian.AppendUint64(nil, historyVersion)); err != nil {
		return err
	}
	if err := batch.Put(histKeyGenesis, h.genesis.Bytes()); err != nil {
		return err
	}
	if err := batch.Put(histKeyCodes, encodeHistCodes(h.codes)); err != nil {
		return err
	}
	if err := batch.Put(histKeyTip, encodeHistTip(tip)); err != nil {
		return err
	}
	if err := batch.Write(); err != nil {
		return err
	}
	h.setTip(tip)
	h.repairFrom, h.repairLooks = 0, nil
	return nil
}

// Tip is the last block indexed.
func (h *historyIndex) Tip() histTip {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.tip
}

func (h *historyIndex) setTip(t histTip) {
	h.mu.Lock()
	h.tip = t
	h.mu.Unlock()
}

// start has the index follow the chain until Close.
func (h *historyIndex) start() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.started || h.closing {
		return
	}
	h.started = true
	go h.run()
}

// Close stops the indexer, waiting for the step it's in, and closes the
// index. It must be called before the chain's database is closed.
func (h *historyIndex) Close() {
	h.closeOnce.Do(func() {
		h.mu.Lock()
		h.closing = true
		started := h.started
		h.mu.Unlock()
		close(h.quit)
		if started {
			<-h.done
		}
		if err := h.db.Close(); err != nil {
			logging.Warn("Failed to close the history index", "err", err)
		}
	})
}

func (h *historyIndex) closed() bool {
	select {
	case <-h.quit:
		return true
	default:
		return false
	}
}

// run follows the chain: a step at a time while there are blocks to
// index, then waiting for the next head, or a poll's worth of time for
// the blocks a snap sync adds without one.
func (h *historyIndex) run() {
	defer close(h.done)

	heads := make(chan validation.ChainHeadEvent, 16)
	sub := h.bc.SubscribeChainHeadEvent(heads)
	defer sub.Unsubscribe()
	poll := time.NewTicker(historyPoll)
	defer poll.Stop()

	// Building from far behind, it says so as it starts and as it's done
	building := false
	for {
		from := h.Tip().num
		more, err := h.step()
		wait := time.Duration(0)
		switch {
		case errors.Is(err, errHistoryClosed):
			return
		case err != nil:
			logging.Warn("Failed to update the history index", "err", err)
			wait = historyRetry
		case more:
			if !building {
				building = true
				logging.Info("Building the history index", "from", from, "head", historyHead(h.bc))
			}
			continue
		}
		if building && err == nil {
			building = false
			logging.Info("History index up to date", "block", h.Tip().num)
		}
		var retry <-chan time.Time
		if wait > 0 {
			retry = time.After(wait)
		}
		select {
		case <-h.quit:
			return
		case <-retry:
		case <-heads:
		case <-poll.C:
		}
	}
}

// step brings the index one step closer to the chain: unwinding the
// blocks a reorg (or a rewind of the head) took off it, or indexing up to
// historyStepBlocks more. It reports whether there's more to do.
func (h *historyIndex) step() (bool, error) {
	if h.closed() {
		return false, errHistoryClosed
	}
	target := historyHead(h.bc)
	tip := h.Tip()
	if tip.num > target || rawdb.ReadCanonicalHash(h.chain, tip.num) != tip.hash {
		err := h.unwind(target)
		return true, err
	}
	if tip.num == target {
		return false, h.repair(tip)
	}
	end := min(target, tip.num+historyStepBlocks)
	blocks := h.load(tip.num+1, end, h.bc.CurrentBlock().NumberU64())

	batch := h.db.NewBatch()
	cur := tip
	flush := func() error {
		if err := batch.Put(histKeyTip, encodeHistTip(cur)); err != nil {
			return err
		}
		if err := batch.Write(); err != nil {
			return err
		}
		batch.Reset()
		h.setTip(cur)
		return nil
	}
	for _, b := range blocks {
		// A block not there yet, or one off another branch than the tip's
		// (a reorg as it was read): the next step sees to them
		if b.block == nil || b.block.ParentHash() != cur.hash {
			break
		}
		num := b.block.NumberU64()
		if b.bare {
			if err := batch.Put(histBareKey(num), b.block.Hash().Bytes()); err != nil {
				return false, err
			}
		}
		for _, e := range b.entries {
			if err := batch.Put(histEntryKey(e.addr, num, e.pos), []byte{e.roles}); err != nil {
				return false, err
			}
		}
		for _, u := range b.uses {
			if err := batch.Put(histUseKey(u, num), []byte{u.how}); err != nil {
				return false, err
			}
		}
		// Only the blocks a reorg could still take off keep an undo record
		if num+historyUndoDepth > target {
			undo := histUndo{hash: b.block.Hash(), parent: cur.hash, entries: b.entries, uses: b.uses}
			if err := batch.Put(histUndoKey(num), encodeHistUndo(undo)); err != nil {
				return false, err
			}
		}
		if num > historyUndoDepth {
			if err := batch.Delete(histUndoKey(num - historyUndoDepth)); err != nil {
				return false, err
			}
		}
		cur = histTip{num: num, hash: b.block.Hash()}
		if batch.ValueSize() >= 10*dbstore.IdealBatchSize {
			if err := flush(); err != nil {
				return false, err
			}
		}
	}
	if err := flush(); err != nil {
		return false, err
	}
	return cur.num < target, nil
}

// loadedBlock is a block read for indexing, with its entries and the
// tokens used in it; bare when they were made without its receipts.
type loadedBlock struct {
	block   *types.Block
	entries []histEntry
	uses    []histUse
	bare    bool
}

// load reads the canonical blocks from..to and works out their entries,
// several at a time: recovering each sender is most of the work. A block
// the chain doesn't hold (yet) is left nil, and so is one whose receipts
// it doesn't, unless it's at or below the head, imported, which has them:
// one there that hasn't is indexed without its failures and events, not
// waited for, and marked for repair to index again once it has them. So
// is one where a quantum-safe account couldn't be told for genuine (its
// uses not written, the head's state past it not there yet: a snap sync),
// to index again once it can (R65).
func (h *historyIndex) load(from, to, imported uint64) []loadedBlock {
	out := make([]loadedBlock, to-from+1)
	config := h.bc.Config()
	workers := max(1, min(runtime.NumCPU()/2, len(out)))
	next := make(chan int)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			// Each worker its own: a state is for one goroutine
			accounts := newPQAccountCheck(h.bc, h.codes, true)
			for i := range next {
				num := from + uint64(i)
				hash := rawdb.ReadCanonicalHash(h.chain, num)
				if hash == (util.Hash{}) {
					continue
				}
				block := rawdb.ReadBlock(h.chain, hash, num)
				if block == nil {
					continue
				}
				receipts := rawdb.ReadRawReceipts(h.chain, hash, num)
				bare := false
				if len(receipts) != len(block.Transactions()) {
					if num > imported {
						continue
					}
					logging.Warn("Indexing a block without its receipts", "block", num, "hash", hash)
					receipts, bare = nil, true
				}
				signer := types.MakeSigner(config, block.Number())
				accounts.forBlock(num)
				entries, uses := blockEntries(block, signer, receipts, accounts), blockUses(block, signer, receipts, accounts)
				out[i] = loadedBlock{block: block, entries: entries, uses: uses, bare: bare || accounts.unsure}
			}
		}()
	}
	for i := range out {
		if h.closed() {
			break
		}
		next <- i
	}
	close(next)
	wg.Wait()
	return out
}

// unwind takes off the index the blocks no longer on the canonical chain,
// and those past target, down to where the index and the chain agree.
// Past the undo records it can't: the index is built again.
func (h *historyIndex) unwind(target uint64) error {
	cur := h.Tip()
	from := cur.num
	batch := h.db.NewBatch()
	for cur.num > 0 && (cur.num > target || rawdb.ReadCanonicalHash(h.chain, cur.num) != cur.hash) {
		raw, err := h.db.Get(histUndoKey(cur.num))
		undo, ok := decodeHistUndo(raw)
		if err != nil || !ok || undo.hash != cur.hash {
			logging.Warn("Rebuilding the history index after a deep reorg", "block", cur.num)
			return h.clear()
		}
		for _, e := range undo.entries {
			if err := batch.Delete(histEntryKey(e.addr, cur.num, e.pos)); err != nil {
				return err
			}
		}
		for _, u := range undo.uses {
			if err := batch.Delete(histUseKey(u, cur.num)); err != nil {
				return err
			}
		}
		if err := batch.Delete(histUndoKey(cur.num)); err != nil {
			return err
		}
		if err := batch.Delete(histBareKey(cur.num)); err != nil {
			return err
		}
		delete(h.repairLooks, cur.num)
		cur = histTip{num: cur.num - 1, hash: undo.parent}
		if batch.ValueSize() >= 10*dbstore.IdealBatchSize {
			if err := batch.Put(histKeyTip, encodeHistTip(cur)); err != nil {
				return err
			}
			if err := batch.Write(); err != nil {
				return err
			}
			batch.Reset()
			h.setTip(cur)
		}
	}
	if cur.num == 0 && cur.hash != h.genesis {
		return h.clear()
	}
	if err := batch.Put(histKeyTip, encodeHistTip(cur)); err != nil {
		return err
	}
	if err := batch.Write(); err != nil {
		return err
	}
	h.setTip(cur)
	logging.Info("Unwound the history index", "from", from, "to", cur.num)
	return nil
}

// historyRepairBlocks bounds the blocks one repair indexes again, and
// historyRepairScan the marks it looks through for them. historyRepairWait
// is how long a run of the app goes on looking for a marked block's
// receipts, from the first time it looked, before it gives up on them
// until the next run: a chain that lost them for good would have it read
// the same blocks every step. It is a time, not a count of tries: repair
// runs whenever the index is at the head, on each new head and each poll
// (historyPoll), so a count would be used up in a few minutes. Tests
// lower them, and move historyNow.
var (
	historyRepairBlocks = 64
	historyRepairScan   = 4096
	historyRepairWait   = 30 * time.Minute
	historyNow          = time.Now
)

// repairLook is how repair has looked for a marked block's receipts in
// this run, or to tell its quantum-safe accounts for genuine: since when,
// and whether it has given up on them.
type repairLook struct {
	since  time.Time
	gaveUp bool
}

// lookAgain notes that repair looked at marked block num and must look
// again, and reports whether it gives up on it now, having looked for
// historyRepairWait: it's left alone until the app runs again. run's
// alone.
func (h *historyIndex) lookAgain(num uint64) bool {
	if h.repairLooks == nil {
		h.repairLooks = map[uint64]repairLook{}
	}
	now := historyNow()
	look, ok := h.repairLooks[num]
	if !ok {
		look.since = now
	}
	gaveUp := !look.gaveUp && now.Sub(look.since) >= historyRepairWait
	look.gaveUp = look.gaveUp || gaveUp
	h.repairLooks[num] = look
	return gaveUp
}

// repair indexes again, with their receipts, the blocks up to tip that
// were indexed without them (load), once the chain has them: their
// failures, events, tokens and payees; and those where a quantum-safe
// account couldn't be told for genuine, once it can (the head's state at
// or past them), which isn't counted as a look. A block a reorg took off
// since loses its mark (unwind); one still without its receipts keeps it.
// What a block's undo record lists is kept with what's indexed again, as
// an entry written before stays in the index. Each
// repair goes on from the mark after the last one it looked at, round
// and round, so blocks whose receipts never come can't keep the rest
// waiting; and one it has looked for over historyRepairWait is left
// alone until the app runs again.
func (h *historyIndex) repair(tip histTip) error {
	type bare struct {
		num  uint64
		hash util.Hash
	}
	var marks []bare
	scanned := 0
	// collect reads the marks from start on, stopping before end (if set)
	collect := func(start uint64, end *uint64) error {
		it := h.db.NewIterator(histPrefixBare, binary.BigEndian.AppendUint64(nil, start))
		defer it.Release()
		for len(marks) < historyRepairBlocks && scanned < historyRepairScan && it.Next() {
			k := it.Key()
			if len(k) != len(histPrefixBare)+8 || len(it.Value()) != util.HashLength {
				continue
			}
			num := binary.BigEndian.Uint64(k[len(histPrefixBare):])
			if end != nil && num >= *end {
				break
			}
			scanned++
			h.repairFrom = num + 1
			if h.repairLooks[num].gaveUp {
				continue
			}
			marks = append(marks, bare{num: num, hash: util.BytesToHash(it.Value())})
		}
		return it.Error()
	}
	from := h.repairFrom
	if err := collect(from, nil); err != nil {
		return err
	}
	if from > 0 && len(marks) < historyRepairBlocks && scanned < historyRepairScan {
		// Round again from the first
		h.repairFrom = 0
		if err := collect(0, &from); err != nil {
			return err
		}
	}
	if len(marks) == 0 {
		return nil
	}
	config := h.bc.Config()
	accounts := newPQAccountCheck(h.bc, h.codes, true)
	batch := h.db.NewBatch()
	for _, m := range marks {
		if m.num > tip.num || rawdb.ReadCanonicalHash(h.chain, m.num) != m.hash {
			// Not the index's block (any more): unwind sees to its entries
			if err := batch.Delete(histBareKey(m.num)); err != nil {
				return err
			}
			delete(h.repairLooks, m.num)
			continue
		}
		if !accounts.canTell(m.num) {
			// Not yet: the head's state isn't at the block
			continue
		}
		block := rawdb.ReadBlock(h.chain, m.hash, m.num)
		var receipts types.Receipts
		if block != nil {
			receipts = rawdb.ReadRawReceipts(h.chain, m.hash, m.num)
		}
		if block == nil || len(receipts) != len(block.Transactions()) {
			// Not yet
			if h.lookAgain(m.num) {
				logging.Warn("A block's receipts are still missing: indexed without them until the app runs again", "block", m.num, "hash", m.hash)
			}
			continue
		}
		signer := types.MakeSigner(config, block.Number())
		accounts.forBlock(m.num)
		entries := blockEntries(block, signer, receipts, accounts)
		for _, e := range entries {
			if err := batch.Put(histEntryKey(e.addr, m.num, e.pos), []byte{e.roles}); err != nil {
				return err
			}
		}
		// What was used without them is among these
		uses := blockUses(block, signer, receipts, accounts)
		for _, u := range uses {
			if err := batch.Put(histUseKey(u, m.num), []byte{u.how}); err != nil {
				return err
			}
		}
		// A reorg must take the new entries off too, and those written
		// before, which stay
		if raw, err := h.db.Get(histUndoKey(m.num)); err == nil {
			if undo, ok := decodeHistUndo(raw); ok && undo.hash == m.hash {
				undo.entries, undo.uses = mergeUndoEntries(undo.entries, entries), mergeUndoUses(undo.uses, uses)
				if err := batch.Put(histUndoKey(m.num), encodeHistUndo(undo)); err != nil {
					return err
				}
			}
		}
		if accounts.unsure {
			// Can't tell still (the state missing an account): kept
			// marked, to try again, as a block whose receipts are missing
			// is, and given up on as it is, the state's damage possibly
			// lasting until the app runs again (I1)
			if h.lookAgain(m.num) {
				logging.Warn("A block's quantum-safe accounts still can't be told for genuine: left as indexed until the app runs again", "block", m.num, "hash", m.hash)
			}
			continue
		}
		delete(h.repairLooks, m.num)
		if err := batch.Delete(histBareKey(m.num)); err != nil {
			return err
		}
		logging.Info("Indexed a block again", "block", m.num)
	}
	return batch.Write()
}
