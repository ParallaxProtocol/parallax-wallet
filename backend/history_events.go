// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"fmt"
	"math"
	"math/big"
	"sync"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
	"github.com/ParallaxProtocol/parallax/v2/validation"
	"github.com/ParallaxProtocol/parallax/v2/validation/state"
)

// What a transaction's events say of an account, beyond its sender and
// recipient (docs/virtual-sphincsplus-spec.md §19.2): the token transfers to or from it,
// and, for a quantum-safe account, the intents it ran and the LAX it
// received. Its own events say it; the transaction's input is read only
// when it calls the account's execute directly, since a miner or a
// front-runner may wrap the call in a contract of its own.

// maxHistoryFailure bounds the failed call's revert data an item keeps.
const maxHistoryFailure = 256

var (
	evExecuted = pq.AccountABI.Events["Executed"]
	evRefunded = pq.AccountABI.Events["Refunded"]
	evReceived = pq.AccountABI.Events["Received"]

	evAccountDeployed = pq.FactoryABI.Events["AccountDeployed"]

	// ERC-20 transfer(address,uint256) and transferFrom(address,address,uint256)
	selTransfer     = []byte{0xa9, 0x05, 0x9c, 0xbb}
	selTransferFrom = []byte{0x23, 0xb8, 0x72, 0xdd}

	uint256Pair = abi.Arguments{{Type: mustABIType("uint256")}, {Type: mustABIType("uint256")}}
	uint256Arrs = abi.Arguments{{Type: mustABIType("uint256[]")}, {Type: mustABIType("uint256[]")}}
)

func mustABIType(s string) abi.Type {
	t, err := abi.NewType(s, "", nil)
	if err != nil {
		panic(err)
	}
	return t
}

// maxHistoryTokens bounds the token transfers one item lists: a
// TransferBatch can name any number of token ids.
const maxHistoryTokens = 64

// historyTokens are the token transfers in logs to or from addr, at most
// maxHistoryTokens of them.
func historyTokens(logs []*types.Log, addr util.Address) []HistoryToken {
	var out []HistoryToken
	for _, l := range logs {
		if len(out) >= maxHistoryTokens {
			break
		}
		from, to, ok := tokenParties(l)
		if !ok || (from != addr && to != addr) {
			continue
		}
		base := HistoryToken{Token: l.Address.Hex(), From: from.Hex(), To: to.Hex()}
		switch l.Topics[0] {
		case topicTransfer:
			if len(l.Topics) == 4 {
				base.Standard, base.Amount, base.TokenID = "erc721", "1", l.Topics[3].Big().String()
			} else {
				if len(l.Data) != 32 {
					continue
				}
				base.Standard, base.Amount = "erc20", new(big.Int).SetBytes(l.Data).String()
			}
			out = append(out, base)
		case topicTransferSingle:
			vals, err := uint256Pair.Unpack(l.Data)
			if err != nil {
				continue
			}
			base.Standard, base.TokenID, base.Amount = "erc1155", vals[0].(*big.Int).String(), vals[1].(*big.Int).String()
			out = append(out, base)
		case topicTransferBatch:
			vals, err := uint256Arrs.Unpack(l.Data)
			if err != nil {
				continue
			}
			ids, amounts := vals[0].([]*big.Int), vals[1].([]*big.Int)
			for i := 0; i < len(ids) && i < len(amounts) && len(out) < maxHistoryTokens; i++ {
				t := base
				t.Standard, t.TokenID, t.Amount = "erc1155", ids[i].String(), amounts[i].String()
				out = append(out, t)
			}
		}
	}
	return out
}

// screenTokens keeps of an item's token transfers what the account can
// trust to be its own (spec §19.2: a token's events are the token's word
// only). Any contract can emit a Transfer naming any address, so: a
// transfer of nothing is dropped (address poisoning puts a look-alike
// address in the history with one); one out of the account in a
// transaction it didn't make (send, or run an intent in sent to it
// directly: ranIntent) is dropped unless it has used the token itself;
// every other one from a token it hasn't used, in a transaction it didn't
// make, is marked Unverified.
func screenTokens(tokens []HistoryToken, addr util.Address, initiated bool, used func(token util.Address) bool) []HistoryToken {
	if len(tokens) == 0 {
		return tokens
	}
	out := tokens[:0]
	checked := map[util.Address]bool{}
	for _, t := range tokens {
		if t.Amount == "0" {
			continue
		}
		verified := initiated
		if !verified {
			token := util.HexToAddress(t.Token)
			v, ok := checked[token]
			if !ok {
				v = used != nil && used(token)
				checked[token] = v
			}
			verified = v
		}
		if !verified && util.HexToAddress(t.From) == addr {
			continue
		}
		t.Unverified = !verified
		out = append(out, t)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// tokenMove is a token transfer a transaction's logs show, between any
// two addresses: what markRefused looks for.
type tokenMove struct {
	token, from, to util.Address
	amount          *big.Int // an ERC-20's amount, an ERC-721's token id
	nft             bool
}

// tokenMoves are the ERC-20 and ERC-721 Transfers in logs.
func tokenMoves(logs []*types.Log) []tokenMove {
	var out []tokenMove
	for _, l := range logs {
		if len(l.Topics) == 0 || l.Topics[0] != topicTransfer {
			continue
		}
		m := tokenMove{token: l.Address}
		switch {
		case len(l.Topics) == 3 && len(l.Data) == 32:
			m.amount = new(big.Int).SetBytes(l.Data)
		case len(l.Topics) == 4 && len(l.Data) == 0:
			m.amount, m.nft = l.Topics[3].Big(), true
		default:
			continue
		}
		m.from, m.to = util.BytesToAddress(l.Topics[1].Bytes()), util.BytesToAddress(l.Topics[2].Bytes())
		out = append(out, m)
	}
	return out
}

// historyPQ reads a quantum-safe account's events in one transaction:
// each Executed with the Refunded after it, and each Received. It is nil
// when the account emitted none of them. The caller has checked addr is a
// genuine account (pqAccountCheck): any contract can emit these events.
func historyPQ(tx *types.Transaction, chainID *big.Int, sender util.Address, logs []*types.Log, addr util.Address) *HistoryPQ {
	var out HistoryPQ
	// The input, when it is execute on the account itself
	var direct *pq.SignedIntent
	if to := tx.To(); to != nil && *to == addr {
		direct, _ = pq.UnpackExecute(tx.Data())
	}
	for i, l := range logs {
		if len(l.Topics) == 2 && l.Topics[0] == evAccountDeployed.ID && util.BytesToAddress(l.Topics[1].Bytes()) == addr {
			// The factory that made the account in this transaction: an
			// activation, not a later deposit through it
			out.deployer = l.Address
		}
		if l.Address != addr || len(l.Topics) == 0 {
			continue
		}
		switch l.Topics[0] {
		case evReceived.ID:
			vals, err := evReceived.Inputs.NonIndexed().Unpack(l.Data)
			if err != nil || len(l.Topics) != 2 {
				continue
			}
			out.Received = append(out.Received, HistoryReceived{
				From:     util.BytesToAddress(l.Topics[1].Bytes()).Hex(),
				ValueWei: vals[0].(*big.Int).String(),
			})
		case evExecuted.ID:
			vals, err := evExecuted.Inputs.NonIndexed().Unpack(l.Data)
			if err != nil || len(l.Topics) != 2 {
				continue
			}
			digest := vals[0].([32]byte)
			e := HistoryExecution{
				Nonce:     l.Topics[1].Big().Uint64(),
				Digest:    util.Hash(digest).Hex(),
				Success:   vals[1].(bool),
				FeeWei:    "0",
				Submitter: sender.Hex(),
				Calls:     []HistoryCall{},
			}
			if !e.Success {
				e.Failure, e.FailureCode, e.FailedCall = batchFailure(vals[2].([]byte))
			}
			// Its payout is the next log the account emits
			for _, r := range logs[i+1:] {
				if r.Address != addr || len(r.Topics) != 2 || r.Topics[0] != evRefunded.ID {
					continue
				}
				if rv, err := evRefunded.Inputs.NonIndexed().Unpack(r.Data); err == nil {
					e.FeeTo = util.BytesToAddress(r.Topics[1].Bytes()).Hex()
					e.FeeWei = rv[0].(*big.Int).String()
					e.FeePaid = rv[1].(bool)
				}
				break
			}
			if direct != nil && direct.Intent.Nonce.IsUint64() && direct.Intent.Nonce.Uint64() == e.Nonce &&
				direct.Intent.Digest(chainID, addr) == digest {
				e.Direct, e.Known = true, true
				e.Calls = historyCalls(direct.Intent.Calls)
				e.Cancel = len(e.Calls) == 0
			}
			out.Executions = append(out.Executions, e)
		}
	}
	if len(out.Executions) == 0 && len(out.Received) == 0 {
		return nil
	}
	out.moves = tokenMoves(logs)
	for i := range out.Executions {
		markRefused(&out.Executions[i], out.moves, addr)
	}
	return &out
}

// ranIntent reports whether the account ran an intent of its own in the
// item's transaction, as its only business there: the transaction is
// execute on the account itself, its Executed says that intent's batch
// ran (Direct: nonce and digest match), and p was read for a genuine
// account. What happened in it is its own doing. One that ran inside
// another contract's call isn't: whoever wraps the call (anyone may copy
// it from the pool and front-run it) can do more in the same transaction,
// a spam token's Transfer out of the account among it.
func ranIntent(p *HistoryPQ) bool {
	if p == nil {
		return false
	}
	for _, e := range p.Executions {
		if e.Success && e.Direct {
			return true
		}
	}
	return false
}

// executedCalls are the calls of a quantum-safe account's intent that ran
// in tx, and the account: tx is execute on the account itself (as its fee
// reserve and relay services submit it, checkRelayedTx), the account is a
// genuine one by accounts (its code is a listed account's,
// docs/virtual-sphincsplus-spec.md §19.1, since any contract can emit an Executed), and
// its Executed says the batch ran for exactly that intent: its nonce and
// digest. A submission that wraps the call in another contract's isn't
// read: its payees go unlisted. It reads one account per transaction, the
// one tx is sent to.
func executedCalls(tx *types.Transaction, logs []*types.Log, accounts *pqAccountCheck) (util.Address, []pq.Call) {
	to := tx.To()
	if to == nil || accounts == nil || !pq.IsExecute(tx.Data()) {
		return util.Address{}, nil
	}
	var nonce *big.Int
	var digest [32]byte
	for _, l := range logs {
		if l.Address != *to || len(l.Topics) != 2 || l.Topics[0] != evExecuted.ID {
			continue
		}
		if vals, err := evExecuted.Inputs.NonIndexed().Unpack(l.Data); err == nil && vals[1].(bool) {
			nonce, digest = l.Topics[1].Big(), vals[0].([32]byte)
		}
	}
	if nonce == nil {
		return util.Address{}, nil
	}
	si, err := pq.UnpackExecute(tx.Data())
	if err != nil || si.Intent.Nonce == nil || si.Intent.Nonce.Cmp(nonce) != 0 || accounts.chainID == nil ||
		si.Intent.Digest(accounts.chainID, *to) != digest || !accounts.genuine(*to) {
		return util.Address{}, nil
	}
	return *to, si.Intent.Calls
}

// historyPaid is the LAX a quantum-safe account's payment in tx paid addr
// from inside its call (executedCalls): received, though addr is neither
// the transaction's sender nor its recipient.
func historyPaid(tx *types.Transaction, logs []*types.Log, addr util.Address, accounts *pqAccountCheck) []HistoryReceived {
	acct, calls := executedCalls(tx, logs, accounts)
	if acct == addr {
		return nil
	}
	var out []HistoryReceived
	for _, c := range calls {
		if c.Target == addr && c.Value != nil && c.Value.Sign() > 0 {
			out = append(out, HistoryReceived{From: acct.Hex(), ValueWei: c.Value.String()})
		}
	}
	return out
}

// historyCalls are an intent's calls as history shows them.
func historyCalls(calls []pq.Call) []HistoryCall {
	out := make([]HistoryCall, 0, len(calls))
	for _, c := range calls {
		hc := HistoryCall{To: c.Target.Hex(), ValueWei: "0"}
		if c.Value != nil {
			hc.ValueWei = c.Value.String()
		}
		if len(c.Data) > 0 {
			hc.Data = hexutil.Encode(c.Data)
		}
		out = append(out, hc)
	}
	return out
}

// markRefused flags the token transfers of a batch that ran whose token
// emitted no matching Transfer: some return false instead of reverting,
// and the account takes any call that doesn't revert as done (§19.2). An
// ERC-721's transferFrom matches its Transfer by token id; an ERC-20's may
// move less than asked (a token that takes a fee on transfers) and still
// made it. It runs again once the wallet has filled in calls from its own
// record of an intent (decoratePQHistory).
func markRefused(e *HistoryExecution, moves []tokenMove, addr util.Address) {
	for i := range e.Calls {
		c := &e.Calls[i]
		c.Refused = false
		if !e.Success {
			continue
		}
		data, err := hexutil.Decode(c.Data)
		if c.Data == "" || err != nil || len(data) < 4 {
			continue
		}
		var from, to util.Address
		var amount *big.Int
		nft := false
		switch {
		case bytes.Equal(data[:4], selTransfer) && len(data) == 4+64:
			from, to, amount = addr, util.BytesToAddress(data[4:36]), new(big.Int).SetBytes(data[36:68])
		case bytes.Equal(data[:4], selTransferFrom) && len(data) == 4+96:
			from, to, amount = util.BytesToAddress(data[4:36]), util.BytesToAddress(data[36:68]), new(big.Int).SetBytes(data[68:100])
			nft = true // an ERC-721's has the same selector
		default:
			continue
		}
		token := util.HexToAddress(c.To)
		found := false
		for _, m := range moves {
			if m.token != token || m.from != from || m.to != to {
				continue
			}
			if m.nft {
				found = nft && m.amount.Cmp(amount) == 0
			} else {
				found = m.amount.Cmp(amount) == 0 || (m.amount.Sign() > 0 && m.amount.Cmp(amount) < 0)
			}
			if found {
				break
			}
		}
		c.Refused = !found
	}
}

var (
	errCallFailed   = pq.AccountABI.Errors["CallFailed"]
	errReserveSpent = pq.AccountABI.Errors["ReserveSpent"]
)

// batchFailure is a failed batch's revert data as history shows it: which
// call failed and its reason (the account's CallFailed), a batch that
// would have spent the fee reserve (ReserveSpent), else a reason when the
// data has one, or the data itself, cut short. code names the first two
// for the app to say in the user's language: "callFailed" (call is the
// call's index, from 0; the text has no reason when the call gave none)
// or "reserveSpent".
func batchFailure(data []byte) (text, code string, call *int) {
	if len(data) >= 4 {
		switch {
		case bytes.Equal(data[:4], errCallFailed.ID[:4]):
			vals, err := errCallFailed.Inputs.Unpack(data[4:])
			if err != nil {
				break
			}
			index := vals[0].(*big.Int)
			if !index.IsInt64() || index.Int64() > math.MaxInt32 {
				break
			}
			i := int(index.Int64())
			// No reason is said as the app says it, in the user's language
			if reason := failureText(vals[1].([]byte)); reason != "" {
				return fmt.Sprintf("call %d failed: %s", i+1, reason), "callFailed", &i
			}
			return fmt.Sprintf("call %d failed", i+1), "callFailed", &i
		case bytes.Equal(data[:4], errReserveSpent.ID[:4]) && len(data) == 4:
			return "the batch would have spent the fee reserve", "reserveSpent", nil
		}
	}
	return failureText(data), "", nil
}

// failureText is revert data as history shows it: its reason when it has
// one, else the data, cut short.
func failureText(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	if s, err := abi.UnpackRevert(data); err == nil {
		if len(s) > maxHistoryFailure {
			s = s[:maxHistoryFailure]
		}
		return s
	}
	if len(data) > maxHistoryFailure {
		data = data[:maxHistoryFailure]
	}
	return hexutil.Encode(data)
}

// historyDirections are what an item is to addr: outgoing (it sent the
// transaction, ran an intent in it, or a token left it) and incoming (it
// received the transaction's LAX, a Received, or a token).
func historyDirections(it HistoryTx, addr util.Address) (in, out bool) {
	if it.Kind == "mined" {
		return false, false
	}
	fromMe := it.From != "" && util.HexToAddress(it.From) == addr
	toMe := it.To != "" && util.HexToAddress(it.To) == addr
	if it.PQ != nil {
		out = len(it.PQ.Executions) > 0
		in = len(it.PQ.Received) > 0
		// A plain transaction to the account is what makes its Received
		toMe = false
	}
	in = in || len(it.Paid) > 0
	out = out || fromMe
	in = in || toMe
	for _, t := range it.Tokens {
		out = out || util.HexToAddress(t.From) == addr
		in = in || util.HexToAddress(t.To) == addr
	}
	return in, out
}

// historyFailed is whether an item failed: its transaction, or a batch
// it ran.
func historyFailed(it HistoryTx) bool {
	if it.Failed {
		return true
	}
	if it.PQ != nil {
		for _, e := range it.PQ.Executions {
			if !e.Success {
				return true
			}
		}
	}
	return false
}

// keepItem is the filter's check on an item itself, after the index's on
// its roles, which can't tell an account's own events apart.
func (q *histQuery) keepItem(it HistoryTx) bool {
	switch q.filter {
	case "in":
		in, out := historyDirections(it, q.addr)
		return in && !out
	case "out":
		_, out := historyDirections(it, q.addr)
		return out
	case "failed":
		return historyFailed(it)
	}
	return true
}

// pqAccountCodes are the runtime code hashes of the genuine quantum-safe
// accounts on a chain (docs/virtual-sphincsplus-spec.md §17, §19.1): its entries' in
// the deployment list l, or by default the list the wallet ships and, on
// the development chain, that chain's own (pq.DevDeployments). Every
// account's state is in its storage, so its runtime code is the same for
// all of an entry's accounts.
func pqAccountCodes(l *pq.DeploymentList, chainID uint64) map[util.Hash]bool {
	out := map[util.Hash]bool{}
	add := func(l *pq.DeploymentList) {
		if l == nil {
			return
		}
		for _, e := range l.ForChain(chainID) {
			out[e.AccountCodeHash] = true
		}
	}
	if l != nil {
		add(l)
		return out
	}
	if c, ok := shippedCodes.Load(chainID); ok {
		return c.(map[util.Hash]bool)
	}
	if shipped, err := pq.Deployments(); err == nil {
		add(shipped)
	}
	if chainID == devNetworkID {
		if dev, err := pq.DevDeployments(devNetworkID); err == nil {
			add(dev)
		}
	}
	shippedCodes.Store(chainID, out)
	return out
}

// shippedCodes keeps pqAccountCodes' answers from the shipped lists, by
// chain ID: they don't change while the app runs. Callers don't change
// them either.
var shippedCodes sync.Map

// pqAccountCheck tells a genuine quantum-safe account by the code it holds
// at the chain head, read once per address: any contract can emit an
// account's events, only a genuine account's are its own. Without the
// head's state (a snap sync still downloading it), an address's code is
// unknown. Nor can it tell that an address isn't genuine for a block past
// the head (forBlock): a snap sync indexes the blocks it downloads while
// the head is still its first block, whose state holds no account. The
// index marks a block where it couldn't tell (unsure) for repair, which
// indexes it again once it can (R65). It is for one goroutine.
type pqAccountCheck struct {
	codes   map[util.Hash]bool
	chainID *big.Int // whose intents' digests to check
	bc      *validation.BlockChain
	// lenient takes an address it can't tell for genuine, as the index
	// does: it only lists where to look, what is read is checked again
	lenient bool

	opened bool
	st     *state.StateDB
	head   uint64 // the block st is the state of
	seen   map[util.Address]bool
	// at is the block looked at (forBlock), 0 for none: the read path's,
	// for blocks the head has; unsure is set once an address in it
	// couldn't be told for genuine though the chain lists account code
	at     uint64
	unsure bool
}

// forBlock has the check look at block num next, and starts over whether
// it couldn't tell an address there (unsure).
func (c *pqAccountCheck) forBlock(num uint64) {
	if c != nil {
		c.at, c.unsure = num, false
		// A state read error sticks to the StateDB: read a fresh one, so
		// one damaged block doesn't leave later blocks of the pass unsure
		if c.st != nil && c.st.Error() != nil {
			c.st, c.opened = nil, false
		}
	}
}

// canTell reports whether the check can tell any address for genuine in
// block num: the chain lists account code, and the head's state, which it
// reads, is there and at or past num.
func (c *pqAccountCheck) canTell(num uint64) bool {
	if c == nil || len(c.codes) == 0 {
		return true // nothing to tell, now or later
	}
	c.open()
	return c.st != nil && c.head >= num
}

// accountCheckHead is the head whose state a pqAccountCheck reads: the
// chain's. Tests move it back, as a snap sync has it while it downloads
// the blocks past it.
var accountCheckHead = func(bc *validation.BlockChain) *types.Block { return bc.CurrentBlock() }

// accountCheckState opens the state a pqAccountCheck reads, the head's:
// the chain's. Tests give one missing some of its nodes, as a damaged
// database has it.
var accountCheckState = func(bc *validation.BlockChain, root util.Hash) (*state.StateDB, error) { return bc.StateAt(root) }

// open reads the head's state, once.
func (c *pqAccountCheck) open() {
	if c.opened {
		return
	}
	c.opened = true
	if c.bc != nil {
		if head := accountCheckHead(c.bc); head != nil {
			if st, err := accountCheckState(c.bc, head.Root()); err == nil {
				c.st, c.head = st, head.NumberU64()
			}
		}
	}
}

func newPQAccountCheck(bc *validation.BlockChain, codes map[util.Hash]bool, lenient bool) *pqAccountCheck {
	return &pqAccountCheck{codes: codes, chainID: bc.Config().ChainID, bc: bc, lenient: lenient, seen: map[util.Address]bool{}}
}

// genuine reports whether addr is a genuine account; strictly, unless the
// check is lenient: then also when the chain has no listed account code
// or the head's state can't be read.
func (c *pqAccountCheck) genuine(addr util.Address) bool {
	ok, told := c.tell(addr)
	if !told {
		return c.lenient
	}
	return ok
}

// known reports whether addr is a genuine account by the strict check,
// whether this one is lenient or not: the chain lists account code, the
// head's state holds addr's, and it is listed. What the index writes on
// its word alone (blockUses' useRan) is written only when this says so.
func (c *pqAccountCheck) known(addr util.Address) bool {
	ok, told := c.tell(addr)
	return told && ok
}

// tell reports whether addr is a genuine account, and whether that could
// be told at all: not when the chain lists no account code, or the head's
// state can't be read; nor that it isn't, for a block past the head (an
// account deployed since may be genuine there). Where the chain lists
// account code and it can't tell, the check is unsure.
func (c *pqAccountCheck) tell(addr util.Address) (ok, told bool) {
	if c == nil {
		return false, true
	}
	if len(c.codes) == 0 {
		return false, false
	}
	if ok, done := c.seen[addr]; done {
		// Genuine at the head is genuine in any block: its code never
		// changes
		if ok || c.at <= c.head {
			return ok, true
		}
		c.unsure = true
		return false, false
	}
	c.open()
	if c.st == nil {
		c.unsure = true
		return false, false
	}
	hash := c.st.GetCodeHash(addr)
	if c.st.Error() != nil {
		// The state is missing the account: not known either way
		c.unsure = true
		return false, false
	}
	ok = c.codes[hash]
	c.seen[addr] = ok
	if !ok && c.at > c.head {
		c.unsure = true
		return false, false
	}
	return ok, true
}

// accountCodes are the genuine quantum-safe accounts' code hashes on the
// chain bc follows, by the deployment list the wallet uses (pqList).
func (n *NodeController) accountCodes(bc *validation.BlockChain) map[util.Hash]bool {
	return pqAccountCodes(n.pqList.Load(), bc.Config().ChainID.Uint64())
}
