// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"math/big"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// A quantum-safe account's history (docs/virtual-sphincsplus-spec.md §19.2): the index
// lists the transactions it emitted events in, history_events.go reads
// them, and the wallet adds what only it knows: the calls of an intent a
// miner or front-runner wrapped in another contract, from its own record
// of what it signed; which calls topped up the account's own fee reserve;
// and who really paid a deposit the factory forwarded, its activation
// among them. LAX that came with no event (paid before the account
// existed, or by a contract's SELFDESTRUCT) shows as "other incoming",
// from the balance against the sum of what is known.

// PQHistory reads a page of a quantum-safe account's history, by its ID:
// History's, which reads one by its address as any other account's.
func (w *Wallet) PQHistory(id string, q HistoryQuery) (HistoryPage, error) {
	if err := w.requireOpen(); err != nil {
		return HistoryPage{}, err
	}
	a, err := w.pqAccountByID(id)
	if err != nil {
		return HistoryPage{}, err
	}
	q.Address = a.Address
	return w.History(q)
}

// historyAccount is a wallet account whose balance and history the app
// reads by its address: a standard one, or a quantum-safe one (pq set),
// whose history the wallet decorates with what only it knows.
func (w *Wallet) historyAccount(address string) (util.Address, *pqAccount, error) {
	if addr, _, err := w.known(address); err == nil {
		return addr, nil, nil
	}
	if a, ok := pqByKey(w.pqListIfOpen(), address); ok {
		return util.HexToAddress(a.Address), &a, nil
	}
	return util.Address{}, nil, ErrUnknownAccount
}

// pqPending is what of a quantum-safe account's transactions in the pool
// it shows as its own waiting: LAX coming to it. Its payments are its
// intents, which the gas key or a relay service submits in calls to it,
// shown from the wallet's record of them instead (PQIntents).
func pqPending(a pqAccount, pending []TxView) []TxView {
	gasKey := util.HexToAddress(a.GasKey)
	out := pending[:0:0]
	for _, tx := range pending {
		if tx.Kind != "transfer" || util.HexToAddress(tx.From) == gasKey {
			continue
		}
		out = append(out, tx)
	}
	return out
}

func (w *Wallet) pqAccountByID(id string) (pqAccount, error) {
	accounts, err := w.pqAccounts()
	if err != nil {
		return pqAccount{}, err
	}
	for _, a := range accounts {
		if pqID(a) == id {
			return a, nil
		}
	}
	return pqAccount{}, ErrUnknownPQ
}

// decoratePQHistory adds to items what only the wallet knows of them.
func (w *Wallet) decoratePQHistory(a pqAccount, items []HistoryTx) {
	intents, err := w.intentsOf(a.Address)
	if err != nil {
		logging.Warn("Failed to read the quantum-safe intents for history", "err", err)
	}
	own := w.ownAddresses()
	factories := map[util.Address]bool{}
	if list, err := w.pqDeployments(); err == nil {
		for _, e := range list.Entries {
			factories[e.Factory] = true
		}
	}
	gasKey := util.HexToAddress(a.GasKey)
	account := util.HexToAddress(a.Address)
	for i := range items {
		it := &items[i]
		w.nameTokens(it.Tokens)
		if it.PQ == nil {
			continue
		}
		// Anyone can pay an account through the factory's deployAndFund
		// once it exists: only the transaction that made it activated it
		activation := factories[it.PQ.deployer]
		for j := range it.PQ.Received {
			r := &it.PQ.Received[j]
			if factories[util.HexToAddress(r.From)] && it.From != "" {
				r.From = it.From
				r.ViaFactory = activation
			}
		}
		for j := range it.PQ.Executions {
			e := &it.PQ.Executions[j]
			if !e.Known {
				if v, ok := signedVariant(intents, e.Nonce, util.HexToHash(e.Digest)); ok {
					e.Known, e.Cancel = true, v.Cancel
					e.Calls = e.Calls[:0]
					for _, c := range v.Calls {
						hc := HistoryCall{To: util.HexToAddress(c.Target).Hex(), ValueWei: c.Value}
						if len(c.Data) > 0 {
							hc.Data = c.Data.String()
						}
						e.Calls = append(e.Calls, hc)
					}
					markRefused(e, it.PQ.moves, account)
				}
			}
			for k := range e.Calls {
				c := &e.Calls[k]
				to := util.HexToAddress(c.To)
				switch {
				case to == gasKey:
					c.Role = "feeReserve"
				case own[to]:
					c.Role = "own"
				case c.Data == "":
					c.Role = "payment"
				}
			}
		}
	}
}

// signedVariant is the variant of nonce the wallet signed with digest.
func signedVariant(intents []intentRecord, nonce uint64, digest util.Hash) (intentVariant, bool) {
	for _, r := range intents {
		if r.Nonce != nonce {
			continue
		}
		for _, v := range r.Variants {
			if v.Digest == digest {
				return v, true
			}
		}
	}
	return intentVariant{}, false
}

// ownAddresses are every address of the wallet's: its plain accounts, its
// quantum-safe accounts and their gas keys.
func (w *Wallet) ownAddresses() map[util.Address]bool {
	out := map[util.Address]bool{}
	for _, a := range w.addresses() {
		out[a] = true
	}
	accounts, _ := w.pqAccounts()
	for _, a := range accounts {
		for _, s := range []string{a.Address, a.GasKey} {
			if s != "" {
				out[util.HexToAddress(s)] = true
			}
		}
	}
	return out
}

// PQReconcile is a quantum-safe account's balance against its history:
// OtherWei is what came with no event to show it (paid before the account
// existed, or by a contract's SELFDESTRUCT). Complete is unset while the
// history is still being indexed, when nothing can be said.
type PQReconcile struct {
	Complete bool   `json:"complete"`
	Block    uint64 `json:"block"`
	OtherWei string `json:"otherWei"`
}

// pqReconcileCache keeps each account's last reconciliation by head: it
// reads the whole history.
type pqReconcileCache struct {
	mu   sync.Mutex
	byID map[string]PQReconcile
}

// PQReconcile reconciles a quantum-safe account's balance with its
// history, at the chain head.
func (w *Wallet) PQReconcile(id string) (PQReconcile, error) {
	if err := w.requireOpen(); err != nil {
		return PQReconcile{}, err
	}
	a, err := w.pqAccountByID(id)
	if err != nil {
		return PQReconcile{}, err
	}
	prl := w.node.Parallax()
	if prl == nil {
		return PQReconcile{}, ErrNodeStopped
	}
	bc := prl.BlockChain()
	head := bc.CurrentBlock()
	out := PQReconcile{Block: head.NumberU64(), OtherWei: "0"}
	if a.Address == "" || a.State != PQDeployed {
		out.Complete = true
		return out, nil
	}
	w.pqRecon.mu.Lock()
	if c, ok := w.pqRecon.byID[id]; ok && c.Block == out.Block {
		w.pqRecon.mu.Unlock()
		return c, nil
	}
	w.pqRecon.mu.Unlock()

	state, err := bc.StateAt(head.Root())
	if err != nil {
		return PQReconcile{}, ErrNodeSyncing
	}
	addr := util.HexToAddress(a.Address)
	balance := state.GetBalance(addr)
	known := new(big.Int)
	q := HistoryQuery{Address: a.Address}
	for pages := 0; ; pages++ {
		page, err := w.node.AccountHistory(q)
		if err != nil {
			return PQReconcile{}, err
		}
		if !page.Complete {
			return out, nil
		}
		// What a relay service or another contract submitted has its
		// calls from the wallet's record of what it signed
		w.decoratePQHistory(a, page.Transactions)
		for _, it := range page.Transactions {
			if it.Block > out.Block {
				continue
			}
			if !pqCallsKnown(it) {
				// A batch that ran whose calls nothing says (restored
				// without its record): what it paid out isn't known
				return out, nil
			}
			known.Add(known, pqNet(it, out.Block))
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	other := new(big.Int).Sub(balance, known)
	if other.Sign() < 0 {
		// Something left the account that its events don't show: not
		// for the user to see as income
		logging.Debug("A quantum-safe account holds less than its history says", "account", a.Address, "short", new(big.Int).Neg(other))
		other.SetInt64(0)
	}
	out.Complete, out.OtherWei = true, other.String()
	w.pqRecon.mu.Lock()
	if w.pqRecon.byID == nil {
		w.pqRecon.byID = map[string]PQReconcile{}
	}
	w.pqRecon.byID[id] = out
	w.pqRecon.mu.Unlock()
	return out, nil
}

// pqCallsKnown reports whether every batch an item's account ran has its
// calls known: from its input, or from the wallet's record.
func pqCallsKnown(it HistoryTx) bool {
	if it.PQ == nil {
		return true
	}
	for _, e := range it.PQ.Executions {
		if e.Success && !e.Known {
			return false
		}
	}
	return true
}

// pqNet is what an item of a quantum-safe account's changed its balance
// by, as its events say: what it received, less what its batches paid out
// and what it paid their submitters; a mined block's reward once it is
// spendable at head.
func pqNet(it HistoryTx, head uint64) *big.Int {
	net := new(big.Int)
	if it.Kind == "mined" {
		if it.MaturesAt <= head {
			net.Set(decimalWei(it.ValueWei))
		}
		return net
	}
	if it.PQ == nil {
		return net
	}
	for _, r := range it.PQ.Received {
		net.Add(net, decimalWei(r.ValueWei))
	}
	for _, e := range it.PQ.Executions {
		if e.FeePaid {
			net.Sub(net, decimalWei(e.FeeWei))
		}
		if e.Success {
			for _, c := range e.Calls {
				net.Sub(net, decimalWei(c.ValueWei))
			}
		}
	}
	return net
}

// Token names, read from the tokens themselves: what they say of
// themselves is untrusted, so it's kept short and plain ASCII, and a
// symbol that imitates LAX's isn't shown. At most maxTokenMeta tokens' are
// kept.
const (
	maxTokenSymbol = 12
	maxTokenMeta   = 1024
	tokenMetaTTL   = time.Hour
)

type tokenMeta struct {
	symbol   string
	suspect  bool // its symbol, as given or as shown, imitates LAX's (laxLookalike)
	decimals *uint8
	at       time.Time
}

type tokenMetaCache struct {
	mu sync.Mutex
	m  map[util.Address]tokenMeta
}

var (
	selSymbol   = []byte{0x95, 0xd8, 0x9b, 0x41}
	selDecimals = []byte{0x31, 0x3c, 0xe5, 0x67}
	stringRet   = abi.Arguments{{Type: mustABIType("string")}}
)

// nameTokens fills in each token's symbol and decimals, when it answers.
// One whose symbol imitates LAX's is named by its address alone, marked
// SuspectSymbol and Unverified.
func (w *Wallet) nameTokens(tokens []HistoryToken) {
	if len(tokens) == 0 {
		return
	}
	var caller pq.Caller
	var done func()
	defer func() {
		if done != nil {
			done()
		}
	}()
	for i := range tokens {
		t := &tokens[i]
		addr := util.HexToAddress(t.Token)
		w.tokens.mu.Lock()
		m, ok := w.tokens.m[addr]
		w.tokens.mu.Unlock()
		if !ok || time.Since(m.at) > tokenMetaTTL {
			if caller == nil {
				_, c, _, closeFn, err := w.pqNode()
				if err != nil {
					return
				}
				caller, done = c, closeFn
			}
			m = readTokenMeta(caller, addr)
			w.tokens.mu.Lock()
			if w.tokens.m == nil || len(w.tokens.m) >= maxTokenMeta {
				w.tokens.m = map[util.Address]tokenMeta{}
			}
			w.tokens.m[addr] = m
			w.tokens.mu.Unlock()
		}
		t.Symbol, t.Decimals = m.symbol, m.decimals
		if m.suspect {
			t.Symbol, t.SuspectSymbol, t.Unverified = "", true, true
		}
	}
}

func readTokenMeta(c pq.Caller, token util.Address) tokenMeta {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	m := tokenMeta{at: time.Now()}
	if ret, err := c.Call(ctx, pq.CallMsg{To: token, Data: selSymbol, Gas: 100_000}, nil); err == nil {
		m.symbol = tokenSymbol(ret)
		// As it gave it, and as it would be shown: "LAXж" and "LAX$" show
		// as LAX once kept to ASCII
		m.suspect = laxLookalike(tokenSymbolRaw(ret)) || laxLookalike(m.symbol)
	}
	if ret, err := c.Call(ctx, pq.CallMsg{To: token, Data: selDecimals, Gas: 100_000}, nil); err == nil && len(ret) == 32 {
		v := new(big.Int).SetBytes(ret)
		if v.IsUint64() && v.Uint64() <= 36 {
			d := uint8(v.Uint64())
			m.decimals = &d
		}
	}
	return m
}

// tokenSymbolRaw is symbol()'s answer as the token gave it: an ABI
// string, or a bytes32 (as some old tokens have it).
func tokenSymbolRaw(ret []byte) string {
	if vals, err := stringRet.Unpack(ret); err == nil {
		return vals[0].(string)
	}
	if len(ret) == 32 {
		return strings.TrimRight(string(ret), "\x00")
	}
	return ""
}

// tokenSymbol is symbol()'s answer kept to ASCII letters, digits and
// ".-_", at most maxTokenSymbol of them: no look-alike letters from other
// scripts, no direction marks, nothing invisible.
func tokenSymbol(ret []byte) string {
	var b strings.Builder
	for _, r := range tokenSymbolRaw(ret) {
		if b.Len() == maxTokenSymbol {
			break
		}
		if r < unicode.MaxASCII && (unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '-' || r == '_') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// laxConfusables fold what can pass for the letters of LAX: the Latin,
// Greek, Cyrillic and full-width look-alikes, and digits and signs that
// read as them.
var laxConfusables = map[rune]rune{
	'l': 'L', '1': 'L', 'I': 'L', 'i': 'L', '|': 'L', 'ǀ': 'L', 'Ӏ': 'L', 'ⅼ': 'L', 'Ⅼ': 'L', 'Ｌ': 'L', 'ｌ': 'L', 'ʟ': 'L', 'ℓ': 'L', 'Ι': 'L', 'І': 'L', 'ӏ': 'L',
	'a': 'A', '4': 'A', '@': 'A', 'Α': 'A', 'А': 'A', 'а': 'A', 'α': 'A', 'Ａ': 'A', 'ａ': 'A', 'ᴀ': 'A', 'ɑ': 'A',
	'x': 'X', '×': 'X', 'Χ': 'X', 'Х': 'X', 'х': 'X', 'χ': 'X', 'Ｘ': 'X', 'ｘ': 'X', 'ⅹ': 'X', 'Ⅹ': 'X', '✕': 'X', '✖': 'X',
}

// laxLookalike reports whether a token's symbol, as it gave it, reads as
// LAX: once what isn't a letter or a digit is dropped (spaces, dots,
// invisible and direction marks) and look-alikes are folded, it is "LAX"
// or "$LAX".
func laxLookalike(symbol string) bool {
	var b strings.Builder
	for _, r := range symbol {
		if f, ok := laxConfusables[r]; ok {
			b.WriteRune(f)
			continue
		}
		if r == '$' || unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(unicode.ToUpper(r))
		}
		if b.Len() > 64 {
			return false
		}
	}
	s := b.String()
	return s == "LAX" || s == "$LAX"
}
