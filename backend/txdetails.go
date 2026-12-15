// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"fmt"
	"math/big"
	"strings"
	"sync"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"

	"github.com/ParallaxProtocol/parallax/v2/dbstore"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
	"github.com/ParallaxProtocol/parallax/v2/validation"
	"github.com/ParallaxProtocol/parallax/v2/validation/rawdb"
)

// TxDetails is everything the node knows of one transaction, for the
// wallet's activity list to show when a row is opened. A transaction still
// in the pool has no block, receipt or fee paid yet: Status is "pending"
// and FeeWei is the most it can cost. Parallax has no base fee: the gas
// price is the whole price per gas. Amounts are decimal wei strings.
type TxDetails struct {
	Hash   string `json:"hash"`
	Status string `json:"status"` // "pending" | "success" | "failed"

	// Where it was included; zero while pending
	Block     uint64 `json:"block"`
	BlockHash string `json:"blockHash"`
	Index     uint64 `json:"index"` // its position in the block
	Timestamp int64  `json:"timestamp"`

	From            string `json:"from"`
	To              string `json:"to"`              // empty for a contract creation
	ContractAddress string `json:"contractAddress"` // the contract it created, if any
	ValueWei        string `json:"valueWei"`
	Nonce           uint64 `json:"nonce"`

	GasLimit    uint64 `json:"gasLimit"`
	GasUsed     uint64 `json:"gasUsed"` // zero while pending
	GasPriceWei string `json:"gasPriceWei"`
	FeeWei      string `json:"feeWei"` // gasUsed × price; gasLimit × price while pending

	Input     string `json:"input"` // 0x-prefixed call data
	SizeBytes uint64 `json:"sizeBytes"`
	Logs      int    `json:"logs"` // events it emitted
}

// TxDetails looks a transaction up by hash, in the chain and then the pool.
func (n *NodeController) TxDetails(hash string) (TxDetails, error) {
	return n.TxDetailsAt(hash, 0, 0)
}

// TxDetailsAt looks a transaction up as TxDetails does, first at the
// position the wallet's history found it in (block, when non-zero, and
// its index there): the node's transaction index holds only the last
// TxLookupLimit blocks' (a year's by default), the history all of them.
func (n *NodeController) TxDetailsAt(hash string, block, index uint64) (TxDetails, error) {
	hash = strings.TrimSpace(hash)
	raw, err := hexutil.Decode(hash)
	if err != nil || len(raw) != util.HashLength {
		return TxDetails{}, fmt.Errorf("invalid transaction hash %q", hash)
	}
	h := util.BytesToHash(raw)
	prl := n.Parallax()
	if prl == nil {
		return TxDetails{}, ErrNodeStopped
	}
	bc := prl.BlockChain()
	signer := types.LatestSignerForChainID(bc.Config().ChainID)

	tx, blockHash, number, index := findTx(bc, prl.ChainDb(), h, block, index)
	if tx == nil {
		tx = prl.TxPool().Get(h)
		if tx == nil {
			return TxDetails{}, fmt.Errorf("transaction %s is not known to the node", hash)
		}
		d := txDetails(tx, signer)
		d.Status = "pending"
		d.FeeWei = new(big.Int).Mul(tx.GasPrice(), new(big.Int).SetUint64(tx.Gas())).String()
		return d, nil
	}

	d := txDetails(tx, signer)
	d.Block = number
	d.BlockHash = blockHash.Hex()
	d.Index = index
	if header := bc.GetHeaderByHash(blockHash); header != nil {
		d.Timestamp = int64(header.Time)
	}
	d.Status = "success"
	if receipts := bc.GetReceiptsByHash(blockHash); index < uint64(len(receipts)) {
		r := receipts[index]
		if r.Status == types.ReceiptStatusFailed {
			d.Status = "failed"
		}
		d.GasUsed = r.GasUsed
		d.Logs = len(r.Logs)
		if r.ContractAddress != (util.Address{}) {
			d.ContractAddress = r.ContractAddress.Hex()
		}
	}
	d.FeeWei = new(big.Int).Mul(tx.GasPrice(), new(big.Int).SetUint64(d.GasUsed)).String()
	return d, nil
}

// findTx finds the canonical transaction h: at block's position index if
// it's there, by the node's transaction index otherwise. tx is nil when
// neither has it.
func findTx(bc *validation.BlockChain, db dbstore.Reader, h util.Hash, block, index uint64) (tx *types.Transaction, blockHash util.Hash, number, at uint64) {
	if block > 0 {
		if b := bc.GetBlockByNumber(block); b != nil {
			if txs := b.Transactions(); index < uint64(len(txs)) && txs[index].Hash() == h {
				return txs[index], b.Hash(), block, index
			}
		}
	}
	return rawdb.ReadTransaction(db, h)
}

// txDetails fills in what the transaction itself carries.
func txDetails(tx *types.Transaction, signer types.Signer) TxDetails {
	d := TxDetails{
		Hash:        tx.Hash().Hex(),
		ValueWei:    tx.Value().String(),
		Nonce:       tx.Nonce(),
		GasLimit:    tx.Gas(),
		GasPriceWei: tx.GasPrice().String(),
		Input:       hexutil.Encode(tx.Data()),
		SizeBytes:   uint64(tx.Size()),
	}
	if from, err := types.Sender(signer, tx); err == nil {
		d.From = from.Hex()
	}
	if to := tx.To(); to != nil {
		d.To = to.Hex()
	}
	return d
}

// walletActivityMaxBlocks bounds one WalletActivity call: a caller that
// fell further behind (the app was asleep) hears of the latest blocks only.
const walletActivityMaxBlocks = 100

// WalletTx is a wallet account's transaction in a block, for the app to
// notify about: money received, or a send confirmed or failed.
type WalletTx struct {
	TxView
	Failed bool `json:"failed"`
}

// WalletActivity is one WalletActivitySince answer: the transactions, and
// the head they were read up to.
type WalletActivity struct {
	Transactions []WalletTx `json:"transactions"`
	Head         uint64     `json:"head"`
	// PQ is what the quantum-safe accounts' events say happened
	PQ []WalletPQEvent `json:"pq"`
}

// WalletActivity lists the transactions from or to any of the wallet's
// accounts in the blocks after `after`, oldest first, and the head it read
// up to, for the next call. LAX a genuine quantum-safe account paid one of
// them from inside its call is listed as a transfer from the account; one
// of the wallet's own quantum-safe accounts' payments is PQActivity's to
// tell, once, as sent.
func (w *Wallet) WalletActivity(after uint64) ([]WalletTx, uint64, error) {
	if err := w.requireOpen(); err != nil {
		return nil, 0, err
	}
	prl := w.node.Parallax()
	if prl == nil {
		return nil, 0, ErrNodeStopped
	}
	bc := prl.BlockChain()
	head := bc.CurrentBlock()
	if head == nil {
		return nil, 0, fmt.Errorf("chain head unavailable")
	}
	headNum := head.NumberU64()
	out := []WalletTx{}
	if after >= headNum {
		return out, headNum, nil
	}
	if headNum-after > walletActivityMaxBlocks {
		after = headNum - walletActivityMaxBlocks
	}

	mine := map[util.Address]bool{}
	for _, addr := range w.addresses() {
		mine[addr] = true
	}
	ownPQ := map[util.Address]bool{}
	for _, a := range w.pqListIfOpen() {
		if a.Address != "" {
			ownPQ[util.HexToAddress(a.Address)] = true
		}
	}
	accounts := newPQAccountCheck(bc, w.node.accountCodes(bc), false)
	signer := types.LatestSignerForChainID(bc.Config().ChainID)
	for num := after + 1; num <= headNum; num++ {
		block := bc.GetBlockByNumber(num)
		if block == nil {
			continue
		}
		var receipts types.Receipts
		for i, tx := range block.Transactions() {
			from, err := types.Sender(signer, tx)
			to := tx.To()
			if !(err == nil && mine[from]) && !(to != nil && mine[*to]) {
				// LAX a quantum-safe account's payment paid one of them from
				// inside its call: told as a transfer from the account
				if !pq.IsExecute(tx.Data()) {
					continue
				}
				if receipts == nil {
					receipts = bc.GetReceiptsByHash(block.Hash())
				}
				if i >= len(receipts) {
					continue
				}
				acct, calls := executedCalls(tx, receipts[i].Logs, accounts)
				if ownPQ[acct] {
					continue
				}
				for _, c := range calls {
					if c.Value == nil || c.Value.Sign() <= 0 || !mine[c.Target] || c.Target == acct {
						continue
					}
					out = append(out, WalletTx{TxView: TxView{
						Hash:      tx.Hash().Hex(),
						Block:     num,
						Timestamp: int64(block.Time()),
						From:      acct.Hex(),
						To:        c.Target.Hex(),
						ValueWei:  c.Value.String(),
						GasUsed:   receipts[i].GasUsed,
						Kind:      "transfer",
					}})
				}
				continue
			}
			if receipts == nil {
				receipts = bc.GetReceiptsByHash(block.Hash())
			}
			v := WalletTx{TxView: TxView{
				Hash:      tx.Hash().Hex(),
				Block:     num,
				Timestamp: int64(block.Time()),
				From:      from.Hex(),
				ValueWei:  tx.Value().String(),
				GasUsed:   tx.Gas(),
				Kind:      "call",
			}}
			switch {
			case to == nil:
				v.Kind = "contract"
			case len(tx.Data()) == 0:
				v.Kind = "transfer"
			}
			if to != nil {
				v.To = to.Hex()
			}
			if i < len(receipts) {
				v.Failed = receipts[i].Status == types.ReceiptStatusFailed
				v.GasUsed = receipts[i].GasUsed
			}
			out = append(out, v)
		}
	}
	return out, headNum, nil
}

// pqFinalMark is how far PQActivity has told of the payments that became
// final: through the block it last told of, as of the head it read to.
// The confirmations needed can change between two calls: the next goes
// on from there, telling of none twice and skipping none.
type pqFinalMark struct {
	mu      sync.Mutex
	set     bool
	head    uint64
	through uint64
}

// PQActivity is WalletActivity's part for quantum-safe accounts: what
// they received and paid in the blocks after `after`, up to head, and the
// payments that became final (finalDepth deep) since the last call.
func (w *Wallet) PQActivity(after, head uint64) []WalletPQEvent {
	out := []WalletPQEvent{}
	accounts, err := w.pqAccounts()
	if err != nil || head <= after {
		return out
	}
	prl := w.node.Parallax()
	if prl == nil {
		return out
	}
	// The blocks whose payments are final now and weren't when last told
	// of: past the last call's (when it read up to after), else those that
	// became final after `after`, at the confirmations set now
	depth := w.finalDepth() - 1
	lowF := uint64(1)
	if after+1 > depth {
		lowF = after + 1 - depth
	}
	w.pqFinal.mu.Lock()
	if w.pqFinal.set && w.pqFinal.head == after {
		lowF = w.pqFinal.through + 1
	}
	var highF uint64
	if head > depth {
		highF = head - depth
	}
	w.pqFinal.set, w.pqFinal.head, w.pqFinal.through = true, head, max(lowF-1, highF)
	w.pqFinal.mu.Unlock()
	if head-after > walletActivityMaxBlocks {
		after = head - walletActivityMaxBlocks
		if head > walletActivityMaxBlocks+depth {
			lowF = max(lowF, head-walletActivityMaxBlocks-depth)
		}
	}
	bc := prl.BlockChain()
	deployed := map[util.Address]pqAccount{}
	for _, a := range accounts {
		if a.State == PQDeployed && a.Address != "" {
			deployed[util.HexToAddress(a.Address)] = a
		}
	}
	if len(deployed) == 0 {
		return out
	}
	hc := newHistCtx(bc, w.node.historyIndex(), w.node.accountCodes(bc))
	// The blocks with news, and those whose payments are now final
	from := min(after+1, max(lowF, 1))
	for num := from; num <= head; num++ {
		block := bc.GetBlockByNumber(num)
		if block == nil {
			continue
		}
		receipts := bc.GetReceiptsByHash(block.Hash())
		if len(receipts) != len(block.Transactions()) {
			continue
		}
		fresh := num > after
		final := num >= lowF && num <= highF
		if !fresh && !final {
			continue
		}
		for i, r := range receipts {
			seen := map[util.Address]bool{}
			for _, l := range r.Logs {
				a, ok := deployed[l.Address]
				if !ok || seen[l.Address] {
					continue
				}
				seen[l.Address] = true
				item, ok := historyItem(bc, block, uint32(i), l.Address, hc)
				if !ok || item.PQ == nil {
					continue
				}
				w.decoratePQHistory(a, []HistoryTx{item})
				out = append(out, pqEvents(a, item, fresh, final)...)
			}
		}
	}
	return out
}

// WalletPQEvent is one thing to tell the user of a quantum-safe account:
// "received", "sent" (in a block), "final" (finalDepth deep) or "failed" (a batch
// that failed in its block).
type WalletPQEvent struct {
	Account string `json:"account"` // its id
	Kind    string `json:"kind"`
	// ValueWei is what was received, or the payments' total
	ValueWei string `json:"valueWei"`
	// Other is who paid, or the first payment's recipient
	Other string `json:"other"`
	Block uint64 `json:"block"`
	Hash  string `json:"hash"`
}

func pqEvents(a pqAccount, it HistoryTx, fresh, final bool) []WalletPQEvent {
	var out []WalletPQEvent
	ev := func(kind, value, other string) {
		out = append(out, WalletPQEvent{Account: pqID(a), Kind: kind, ValueWei: value, Other: other, Block: it.Block, Hash: it.Hash})
	}
	if fresh {
		for _, r := range it.PQ.Received {
			ev("received", r.ValueWei, r.From)
		}
	}
	for _, e := range it.PQ.Executions {
		total, other := new(big.Int), ""
		for _, c := range e.Calls {
			if c.Role == "feeReserve" {
				continue
			}
			total.Add(total, decimalWei(c.ValueWei))
			if other == "" {
				other = c.To
			}
		}
		switch {
		case e.Cancel || (e.Known && len(e.Calls) == 0):
			// A cancel moves nothing: nothing to tell
		case !e.Success && fresh:
			ev("failed", total.String(), other)
		case e.Success && fresh:
			ev("sent", total.String(), other)
		}
		if e.Success && final && !e.Cancel && (len(e.Calls) > 0 || !e.Known) {
			ev("final", total.String(), other)
		}
	}
	return out
}

// Balances reads every wallet account's balance at the chain head, by
// checksummed address, for the sidebar's account switcher. It is empty
// while the head state is unavailable (a snap sync still downloading it).
func (w *Wallet) Balances() (map[string]string, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	prl := w.node.Parallax()
	if prl == nil {
		return nil, ErrNodeStopped
	}
	out := map[string]string{}
	st, err := prl.BlockChain().State()
	if err != nil {
		return out, nil
	}
	for _, addr := range w.addresses() {
		out[addr.Hex()] = st.GetBalance(addr).String()
	}
	// A quantum-safe account's by its ID too
	for _, a := range w.pqListIfOpen() {
		out[pqID(a)] = st.GetBalance(util.HexToAddress(a.Address)).String()
	}
	return out, nil
}
