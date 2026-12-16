// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"context"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"sync"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
)

// addressCache holds the last AddressSummary per address, valid while
// neither the head nor the history index's tip has moved. The Wallet page
// polls, and most polls land on the same head. The pool's transactions are
// read afresh on every call.
type addressCache struct {
	mu      sync.Mutex
	head    util.Hash
	tip     uint64
	entries map[util.Address]AddressView
}

var addrCache = addressCache{entries: make(map[util.Address]AddressView)}

// AddressSummary returns the balance of addr at the chain head, the newest
// page of its history (history.go) and its transactions still waiting in
// the pool.
func (n *NodeController) AddressSummary(addr string) (AddressView, error) {
	addr = strings.TrimSpace(addr)
	if !util.IsHexAddress(addr) {
		return AddressView{}, fmt.Errorf("invalid address %q", addr)
	}
	parallax := n.Parallax()
	if parallax == nil {
		return AddressView{}, fmt.Errorf("node is not running")
	}
	bc := parallax.BlockChain()
	head := bc.CurrentBlock()
	if head == nil {
		return AddressView{}, fmt.Errorf("chain head unavailable")
	}
	account := util.HexToAddress(addr)
	idx := n.historyIndex()
	var tip uint64
	if idx != nil {
		tip = idx.Tip().num
	}

	addrCache.mu.Lock()
	if addrCache.head != head.Hash() || addrCache.tip != tip {
		addrCache.head = head.Hash()
		addrCache.tip = tip
		addrCache.entries = make(map[util.Address]AddressView)
	}
	if v, ok := addrCache.entries[account]; ok {
		addrCache.mu.Unlock()
		pending, queued := parallax.TxPool().Content()
		v.Pending = poolActivity(pending, queued, account)
		return v, nil
	}
	addrCache.mu.Unlock()

	view := AddressView{
		Address:   account.Hex(),
		HeadBlock: head.NumberU64(),
	}
	// The head state is missing until a snap sync has finished
	if st, err := bc.State(); err == nil {
		view.BalanceWei = st.GetBalance(account).String()
		view.Nonce = st.GetNonce(account)
	}
	page, err := readHistory(bc, idx, histQuery{addr: account, codes: n.accountCodes(bc)}, historyPageSize)
	if err != nil {
		return AddressView{}, err
	}
	view.HistoryPage = page

	addrCache.mu.Lock()
	if addrCache.head == head.Hash() && addrCache.tip == tip {
		addrCache.entries[account] = view
	}
	addrCache.mu.Unlock()
	pending, queued := parallax.TxPool().Content()
	view.Pending = poolActivity(pending, queued, account)
	return view, nil
}

// AccountHistory reads a page of an account's history, as q asks.
func (n *NodeController) AccountHistory(q HistoryQuery) (HistoryPage, error) {
	return n.accountHistoryN(q, historyPageSize)
}

// accountHistoryN reads up to limit items of an account's history, as q asks.
func (n *NodeController) accountHistoryN(q HistoryQuery, limit int) (HistoryPage, error) {
	hq, err := parseHistQuery(q)
	if err != nil {
		return HistoryPage{}, err
	}
	parallax := n.Parallax()
	if parallax == nil {
		return HistoryPage{}, fmt.Errorf("node is not running")
	}
	hq.codes = n.accountCodes(parallax.BlockChain())
	return readHistory(parallax.BlockChain(), n.historyIndex(), hq, limit)
}

// FindHistoryTx finds transaction hash among addr's.
func (n *NodeController) FindHistoryTx(addr, hash string) (HistoryFind, error) {
	addr = strings.TrimSpace(addr)
	if !util.IsHexAddress(addr) {
		return HistoryFind{}, fmt.Errorf("invalid address %q", addr)
	}
	parallax := n.Parallax()
	if parallax == nil {
		return HistoryFind{}, fmt.Errorf("node is not running")
	}
	bc := parallax.BlockChain()
	hc := newHistCtx(bc, n.historyIndex(), n.accountCodes(bc))
	return findHistoryTx(bc, parallax.ChainDb(), parallax.TxPool(), util.HexToAddress(addr), hash, hc)
}

// HistoryBlockAt is the newest block mined at or before t (Unix seconds),
// for the history to start from a date.
func (n *NodeController) HistoryBlockAt(t int64) (uint64, error) {
	parallax := n.Parallax()
	if parallax == nil {
		return 0, fmt.Errorf("node is not running")
	}
	return blockAt(parallax.BlockChain(), t), nil
}

// ExportHistory writes the whole history q asks for to path as CSV
// (exportHistory), each page decorated first when decorate is set.
func (n *NodeController) ExportHistory(q HistoryQuery, path string, names map[string]string, progress func(done, total uint64), decorate func([]HistoryTx)) (int, error) {
	hq, err := parseHistQuery(q)
	if err != nil {
		return 0, err
	}
	parallax := n.Parallax()
	if parallax == nil {
		return 0, fmt.Errorf("node is not running")
	}
	hq.codes = n.accountCodes(parallax.BlockChain())
	return exportHistory(parallax.BlockChain(), n.historyIndex(), hq, path, names, progress, decorate)
}

// poolActivity lists the pool's transactions from or to account. Queued
// ones (held back by a nonce gap or the balance) are listed with the
// pending: both are waiting. The order holds from one call to the next,
// though the pool hands its transactions over in no order: the account's
// own first, by nonce, the order they'll be mined in; then those sent to
// it, by sender and nonce.
func poolActivity(pending, queued map[util.Address]types.Transactions, account util.Address) []TxView {
	type waiting struct {
		view  TxView
		from  util.Address
		nonce uint64
	}
	var all []waiting
	for _, pool := range []map[util.Address]types.Transactions{pending, queued} {
		for from, txs := range pool {
			for _, tx := range txs {
				to := tx.To()
				if from != account && (to == nil || *to != account) {
					continue
				}
				v := TxView{
					Hash:     tx.Hash().Hex(),
					From:     from.Hex(),
					ValueWei: tx.Value().String(),
					GasUsed:  tx.Gas(),
					Kind:     "call",
				}
				switch {
				case to == nil:
					v.Kind = "contract"
				case len(tx.Data()) == 0:
					v.Kind = "transfer"
				}
				if to != nil {
					v.To = to.Hex()
				}
				all = append(all, waiting{view: v, from: from, nonce: tx.Nonce()})
			}
		}
	}
	sort.Slice(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if mineA, mineB := a.from == account, b.from == account; mineA != mineB {
			return mineA
		}
		if c := bytes.Compare(a.from.Bytes(), b.from.Bytes()); c != 0 {
			return c < 0
		}
		return a.nonce < b.nonce
	})
	out := make([]TxView, len(all))
	for i, w := range all {
		out[i] = w.view
	}
	return out
}

// addressSeen reports whether addr has any history: a transaction from or
// to it, an event it emitted, a token moved to or from it, a block it
// mined. While the history index is still being built, the token events
// naming it as recipient are searched for over the whole chain instead
// (spec §18 step 3: short enough to search).
func (n *NodeController) addressSeen(ctx context.Context, ec *client.Client, addr util.Address) (bool, error) {
	prl := n.Parallax()
	if prl == nil {
		return false, ErrNodeStopped
	}
	bc := prl.BlockChain()
	seen, complete, err := historySeen(ctx, bc, n.historyIndex(), histQuery{addr: addr, codes: n.accountCodes(bc)})
	if err != nil || seen || complete {
		return seen, err
	}
	topic := util.BytesToHash(addr.Bytes())
	for _, q := range [][][]util.Hash{
		{{topicTransfer}, nil, {topic}},
		{{topicTransferSingle, topicTransferBatch}, nil, nil, {topic}},
	} {
		logs, err := ec.FilterLogs(ctx, parallax.FilterQuery{FromBlock: big.NewInt(0), Topics: q})
		if err != nil {
			return false, err
		}
		if len(logs) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// historySeen reports whether q's account has an item of history, and
// whether its history is complete (indexed) for a no to be the answer. A
// page that comes back empty with a Next ran out of its budget on what
// isn't an item (spam's transfers of nothing): the read goes on from it.
func historySeen(ctx context.Context, bc *validation.BlockChain, idx *historyIndex, q histQuery) (seen, complete bool, err error) {
	for {
		page, err := readHistory(bc, idx, q, 1)
		if err != nil {
			return false, false, err
		}
		if len(page.Transactions) > 0 {
			return true, page.Complete, nil
		}
		if page.Next == "" {
			return false, page.Complete, nil
		}
		if err := ctx.Err(); err != nil {
			return false, false, err
		}
		if q.before, err = parseHistCursor(page.Next); err != nil {
			return false, false, err
		}
	}
}

// QuantumSafeAddresses reports which of addrs are quantum-safe accounts:
// those holding a genuine account's code at the chain head (spec §19.1),
// checksummed. An account not yet activated holds no code, so isn't
// among them; nor is any without the node or the head's state (a snap
// sync still downloading it). For a badge only: what is sent is checked
// again where it's quoted.
func (n *NodeController) QuantumSafeAddresses(addrs []string) []string {
	out := []string{}
	prl := n.Parallax()
	if prl == nil {
		return out
	}
	bc := prl.BlockChain()
	codes := n.accountCodes(bc)
	if len(codes) == 0 {
		return out
	}
	st, err := bc.State()
	if err != nil {
		return out
	}
	for _, s := range addrs {
		s = strings.TrimSpace(s)
		if !util.IsHexAddress(s) {
			continue
		}
		addr := util.HexToAddress(s)
		if codes[st.GetCodeHash(addr)] && st.Error() == nil {
			out = append(out, addr.Hex())
		}
	}
	return out
}

// isPQAccountCode reports whether code, read from chain chainID, is a
// genuine quantum-safe account's: a contract the wallet knows, not one to
// warn of.
func (n *NodeController) isPQAccountCode(code []byte, chainID *big.Int) bool {
	if len(code) == 0 || chainID == nil {
		return false
	}
	var list *pq.DeploymentList
	if n != nil {
		list = n.pqList.Load()
	}
	return pqAccountCodes(list, chainID.Uint64())[crypto.Keccak256Hash(code)]
}
