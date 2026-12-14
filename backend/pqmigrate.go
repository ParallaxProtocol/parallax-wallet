// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/wallet"
)

// Upgrading to a quantum-safe account (PQ-ACCOUNT-SPEC.md §10.1, §7.3 "How
// the first funds arrive"; implementation plan §4.4): the LAX of the
// plain accounts the user picks moves into a quantum-safe account, which
// it activates if it isn't yet, and the plain accounts are retired.
//
//   - Exposed sources first: an account that has sent before, or signed a
//     message here, has its public key out already. If one is among the
//     sources and the account isn't active, it activates it with a small
//     deployAndFund, min(1 LAX, max(0.01 LAX, 1%)); the rest moves once the
//     deployed account passes its check (§7.3 step 4).
//   - With every source unexposed, the first activates the account with its
//     whole balance, after the dry run, and the others move theirs in the
//     same round: each key is revealed by one broadcast only.
//   - Each source then moves its balance, less the fee, in one plain
//     transaction; once all of that is final (12 deep) the sources are
//     retired, and LAX that reaches one later is offered to move.
//
// The move is kept in pq.sealed and goes on from where it was after a
// restart; it runs in the accounts' engine (PQRefresh). While it runs the
// wallet doesn't lock itself (W4): locked anyway, it pauses and the app is
// told to unlock. Tokens don't move (W1): the plan lists them.

// Move stages and source states.
const (
	MoveActivating = "activating" // the account's activation in flight
	MoveMoving     = "moving"     // the sources' transfers going out
	MoveFinalizing = "finalizing" // all sent: waiting for 12 blocks
	MoveDone       = "done"

	SourceWaiting = "waiting" // nothing sent yet (or its remainder after activating)
	SourceSent    = "sent"
	SourceMined   = "mined"
	SourceFinal   = "final"
)

// movePlainGas is a plain transfer's gas allowance to an account that may
// not have code yet (§7.3: never 21,000 for a quantum-safe recipient).
const movePlainGas = pqReceiveGas

var (
	ErrPQMoving       = errors.New("wallet: funds are already moving into a quantum-safe account: wait until that's done")
	ErrPQMoveSource   = errors.New("wallet: that account can't be moved from here")
	ErrPQMoveNothing  = errors.New("wallet: pick at least one account with LAX to move")
	ErrPQNotRetired   = errors.New("wallet: that account isn't retired")
	ErrPQRetiredEmpty = errors.New("wallet: nothing to move: the retired account holds less than its fee")
)

// pqMigration is a move in progress, or the last one done.
type pqMigration struct {
	Into    string         `json:"into"` // the quantum-safe account's id
	Started int64          `json:"started"`
	Stage   string         `json:"stage"`
	Sources []pqMoveSource `json:"sources"`
	// Deployer is the source that activates the account; Checked once the
	// deployed account passed its check, for the rest to follow
	Deployer string `json:"deployer,omitempty"`
	Checked  bool   `json:"checked,omitempty"`
}

// pqMoveSource is one plain account being moved.
type pqMoveSource struct {
	Address string `json:"address"`
	Exposed bool   `json:"exposed"`
	State   string `json:"state"`
	TxHash  string `json:"txHash,omitempty"`
	Value   string `json:"value,omitempty"` // wei moved so far
	Block   uint64 `json:"block,omitempty"`
}

// pqRetired is a plain account moved into a quantum-safe one.
type pqRetired struct {
	Address string `json:"address"`
	Into    string `json:"into"`
	At      int64  `json:"at"`
}

// PQMoveSourceView is one account the upgrade can move.
type PQMoveSourceView struct {
	Address    string `json:"address"`
	BalanceWei string `json:"balanceWei"`
	// Exposed: it has sent before, or signed a message here: its public
	// key is out, so it moves first
	Exposed bool `json:"exposed"`
	// Tokens it holds don't move (W1): listed, read-only
	Tokens []HistoryToken `json:"tokens"`
	// StaysBehind is what moving its LAX doesn't move: token approvals,
	// operators, contract ownership and roles it holds
	StaysBehind []PQStaysBehind `json:"staysBehind"`
	// Movable: a key this wallet holds (not watch-only, not on a device)
	Movable bool `json:"movable"`
}

// PQStaysBehind is one thing tied to an old address.
type PQStaysBehind struct {
	Kind     string `json:"kind"` // "approval" | "operator" | "owner" | "role"
	Contract string `json:"contract"`
	Other    string `json:"other,omitempty"` // the spender, operator or role
}

// PQMovePlan is what an upgrade into an account would move, exposed
// accounts first, then by balance.
type PQMovePlan struct {
	Sources []PQMoveSourceView `json:"sources"`
	// FeeWei is about what moving them all costs, FeeMaxWei at most
	FeeWei    string `json:"feeWei"`
	FeeMaxWei string `json:"feeMaxWei"`
}

// PQMoveView is a move in progress, for its progress card.
type PQMoveView struct {
	Into    string             `json:"into"`
	Stage   string             `json:"stage"`
	Sources []PQMoveSourceStep `json:"sources"`
	// Confirmations of the newest source transaction, toward 12
	Confirmations uint64 `json:"confirmations"`
	// Paused: the wallet was locked mid-move
	Paused bool `json:"paused"`
}

// PQMoveSourceStep is one source's progress.
type PQMoveSourceStep struct {
	Address  string `json:"address"`
	State    string `json:"state"`
	ValueWei string `json:"valueWei"`
}

// exposedAddress reports whether addr's public key is out: it has sent a
// transaction (one waiting in the pool too), or signed a message here.
func (w *Wallet) exposedAddress(ctx context.Context, ec *client.Client, store *pqStoreFile, addr util.Address) (bool, error) {
	if slices.ContainsFunc(store.Exposed, func(s string) bool { return strings.EqualFold(s, addr.Hex()) }) {
		return true, nil
	}
	n, err := ec.PendingNonceAt(ctx, addr)
	return n > 0, err
}

// NoteExposed records that addr signed a message here: its public key is
// out though it never sent (spec §10.1 exposure ordering).
func (w *Wallet) NoteExposed(addr util.Address) {
	err := w.updatePQ(func(s *pqStoreFile) error {
		if !slices.ContainsFunc(s.Exposed, func(e string) bool { return strings.EqualFold(e, addr.Hex()) }) {
			s.Exposed = append(s.Exposed, addr.Hex())
		}
		return nil
	})
	if err != nil {
		logging.Warn("Failed to note a signed message's account as exposed", "err", err)
	}
}

// movable reports whether the wallet can sign for acc itself, with no
// device: a key or phrase it holds.
func (w *Wallet) movable(addr util.Address) bool {
	v := w.accountView(addr.Hex())
	return !v.WatchOnly && v.Hardware == ""
}

// PQMovePlan lists what an upgrade into account id could move.
func (w *Wallet) PQMovePlan(id string) (PQMovePlan, error) {
	if err := w.requireOpen(); err != nil {
		return PQMovePlan{}, err
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return PQMovePlan{}, err
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	price, err := w.pqPrice(ctx, ec)
	if err != nil {
		return PQMovePlan{}, err
	}
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	w.pq.mu.Unlock()
	if err != nil {
		return PQMovePlan{}, err
	}
	target, err := findPQ(&store, id)
	if err != nil {
		return PQMovePlan{}, err
	}
	plan := PQMovePlan{Sources: []PQMoveSourceView{}}
	fee := new(big.Int)
	for _, addr := range w.addresses() {
		if slices.ContainsFunc(store.Retired, func(r pqRetired) bool { return strings.EqualFold(r.Address, addr.Hex()) }) {
			continue
		}
		bal, err := ec.BalanceAt(ctx, addr, nil)
		if err != nil {
			return PQMovePlan{}, err
		}
		exposed, err := w.exposedAddress(ctx, ec, &store, addr)
		if err != nil {
			return PQMovePlan{}, err
		}
		src := PQMoveSourceView{Address: addr.Hex(), BalanceWei: bal.String(), Exposed: exposed, Movable: w.movable(addr), Tokens: []HistoryToken{}}
		src.Tokens = w.heldTokens(addr)
		if src.StaysBehind, err = staysBehind(ctx, ec, addr); err != nil {
			return PQMovePlan{}, err
		}
		if bal.Sign() > 0 && src.Movable {
			fee.Add(fee, new(big.Int).Mul(price, big.NewInt(movePlainGas)))
		}
		plan.Sources = append(plan.Sources, src)
	}
	// Activating, if it isn't: about one deployment more
	if target.State == PQCreated {
		fee.Add(fee, new(big.Int).Mul(price, big.NewInt(1_500_000)))
	}
	slices.SortStableFunc(plan.Sources, func(a, b PQMoveSourceView) int {
		if a.Exposed != b.Exposed {
			if a.Exposed {
				return -1
			}
			return 1
		}
		return decimalWei(b.BalanceWei).Cmp(decimalWei(a.BalanceWei))
	})
	plan.FeeWei = fee.String()
	plan.FeeMaxWei = pq.IntentMaxGasPrice(fee, nil).String() // 1.25 times: the price may rise
	return plan, nil
}

// heldTokens are the token contracts a plain account received from, as
// its history has them: listed, not moved (W1).
func (w *Wallet) heldTokens(addr util.Address) []HistoryToken {
	out := []HistoryToken{}
	seen := map[string]bool{}
	q := HistoryQuery{Address: addr.Hex()}
	for pages := 0; pages < 40; pages++ {
		page, err := w.node.AccountHistory(q)
		if err != nil {
			return out
		}
		for _, it := range page.Transactions {
			for _, t := range it.Tokens {
				if util.HexToAddress(t.To) == addr && !seen[t.Token] {
					seen[t.Token] = true
					out = append(out, HistoryToken{Token: t.Token, Standard: t.Standard})
				}
			}
		}
		if page.Next == "" {
			break
		}
		q.Cursor = page.Next
	}
	w.nameTokens(out)
	return out
}

// The events of what stays tied to an address when its LAX moves.
var (
	topicApproval          = crypto.Keccak256Hash([]byte("Approval(address,address,uint256)"))
	topicApprovalForAll    = crypto.Keccak256Hash([]byte("ApprovalForAll(address,address,bool)"))
	topicOwnershipTransfer = crypto.Keccak256Hash([]byte("OwnershipTransferred(address,address)"))
	topicRoleGranted       = crypto.Keccak256Hash([]byte("RoleGranted(bytes32,address,address)"))
	topicRoleRevoked       = crypto.Keccak256Hash([]byte("RoleRevoked(bytes32,address,address)"))
)

// staysBehind finds what stays tied to addr (spec §10.1 step 4): token
// approvals and operators it gave and hasn't taken back, contracts it
// owns, roles it holds. The chain is short enough to search whole.
func staysBehind(ctx context.Context, ec *client.Client, addr util.Address) ([]PQStaysBehind, error) {
	me := util.BytesToHash(addr.Bytes())
	search := func(topics [][]util.Hash) ([]types.Log, error) {
		return ec.FilterLogs(ctx, parallax.FilterQuery{FromBlock: big.NewInt(0), Topics: topics})
	}
	type key struct{ contract, other util.Address }
	approvals := map[key]bool{} // the latest says whether it stands
	logs, err := search([][]util.Hash{{topicApproval}, {me}})
	if err != nil {
		return nil, err
	}
	for _, l := range logs {
		if len(l.Topics) == 3 && len(l.Data) == 32 {
			approvals[key{l.Address, util.BytesToAddress(l.Topics[2].Bytes())}] = new(big.Int).SetBytes(l.Data).Sign() > 0
		} else if len(l.Topics) == 4 {
			// ERC-721: a token's approval, until it moves
			approvals[key{l.Address, util.BytesToAddress(l.Topics[2].Bytes())}] = util.BytesToAddress(l.Topics[2].Bytes()) != (util.Address{})
		}
	}
	operators := map[key]bool{}
	if logs, err = search([][]util.Hash{{topicApprovalForAll}, {me}}); err != nil {
		return nil, err
	}
	for _, l := range logs {
		if len(l.Topics) == 3 && len(l.Data) == 32 {
			operators[key{l.Address, util.BytesToAddress(l.Topics[2].Bytes())}] = l.Data[31] == 1
		}
	}
	owned := map[util.Address]bool{}
	if logs, err = search([][]util.Hash{{topicOwnershipTransfer}, nil, {me}}); err != nil {
		return nil, err
	}
	for _, l := range logs {
		owned[l.Address] = true
	}
	// Given away since
	if logs, err = search([][]util.Hash{{topicOwnershipTransfer}, {me}}); err != nil {
		return nil, err
	}
	for _, l := range logs {
		if len(l.Topics) == 3 && util.BytesToAddress(l.Topics[2].Bytes()) != addr {
			owned[l.Address] = false
		}
	}
	type role struct {
		contract util.Address
		role     util.Hash
	}
	roles := map[role]bool{}
	for _, t := range []util.Hash{topicRoleGranted, topicRoleRevoked} {
		if logs, err = search([][]util.Hash{{t}, nil, {me}}); err != nil {
			return nil, err
		}
		for _, l := range logs {
			if len(l.Topics) == 4 {
				roles[role{l.Address, l.Topics[1]}] = t == topicRoleGranted
			}
		}
	}

	out := []PQStaysBehind{}
	for k, on := range approvals {
		if on {
			out = append(out, PQStaysBehind{Kind: "approval", Contract: k.contract.Hex(), Other: k.other.Hex()})
		}
	}
	for k, on := range operators {
		if on {
			out = append(out, PQStaysBehind{Kind: "operator", Contract: k.contract.Hex(), Other: k.other.Hex()})
		}
	}
	for c, on := range owned {
		if on {
			out = append(out, PQStaysBehind{Kind: "owner", Contract: c.Hex()})
		}
	}
	for r, on := range roles {
		if on {
			out = append(out, PQStaysBehind{Kind: "role", Contract: r.contract.Hex(), Other: r.role.Hex()})
		}
	}
	slices.SortFunc(out, func(a, b PQStaysBehind) int {
		return strings.Compare(a.Kind+a.Contract+a.Other, b.Kind+b.Contract+b.Other)
	})
	return out, nil
}

// PQMove starts moving sources' LAX into account id. The order (exposed
// first) and how the account is activated are the engine's; it takes its
// first step now.
func (w *Wallet) PQMove(id string, sources []string, password string) (PQMoveView, error) {
	if err := w.requireOpen(); err != nil {
		return PQMoveView{}, err
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return PQMoveView{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	var picked []pqMoveSource
	seen := map[util.Address]bool{}
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	if err != nil {
		w.pq.mu.Unlock()
		done()
		return PQMoveView{}, err
	}
	if store.Migration != nil && store.Migration.Stage != MoveDone {
		w.pq.mu.Unlock()
		done()
		return PQMoveView{}, ErrPQMoving
	}
	target, err := findPQ(&store, id)
	if err != nil || target.State == PQWatch {
		w.pq.mu.Unlock()
		done()
		if err == nil {
			err = ErrPQMoveSource
		}
		return PQMoveView{}, err
	}
	for _, s := range sources {
		if !util.IsHexAddress(s) {
			w.pq.mu.Unlock()
			done()
			return PQMoveView{}, ErrPQMoveSource
		}
		addr := util.HexToAddress(s)
		if seen[addr] {
			continue
		}
		seen[addr] = true
		if _, err := w.find(addr.Hex()); err != nil || !w.movable(addr) {
			w.pq.mu.Unlock()
			done()
			return PQMoveView{}, fmt.Errorf("%w: %s", ErrPQMoveSource, addr.Hex())
		}
		bal, err := ec.BalanceAt(ctx, addr, nil)
		if err != nil {
			w.pq.mu.Unlock()
			done()
			return PQMoveView{}, err
		}
		if bal.Sign() == 0 {
			continue
		}
		exposed, err := w.exposedAddress(ctx, ec, &store, addr)
		if err != nil {
			w.pq.mu.Unlock()
			done()
			return PQMoveView{}, err
		}
		picked = append(picked, pqMoveSource{Address: addr.Hex(), Exposed: exposed, State: SourceWaiting})
	}
	done()
	if len(picked) == 0 {
		w.pq.mu.Unlock()
		return PQMoveView{}, ErrPQMoveNothing
	}
	slices.SortStableFunc(picked, func(a, b pqMoveSource) int {
		switch {
		case a.Exposed == b.Exposed:
			return 0
		case a.Exposed:
			return -1
		}
		return 1
	})
	store.Migration = &pqMigration{Into: id, Started: time.Now().Unix(), Stage: MoveMoving, Sources: picked}
	if target.State != PQDeployed {
		store.Migration.Stage = MoveActivating
	}
	err = w.savePQLocked(store)
	w.pq.mu.Unlock()
	if err != nil {
		return PQMoveView{}, err
	}
	logging.Info("Moving funds into a quantum-safe account", "sources", len(picked))
	// Its first step at once; the engine goes on from there
	if err := w.PQRefresh(password); err != nil {
		logging.Warn("The move's first step", "err", err)
	}
	return w.PQMoveStatus()
}

// PQMoveStatus is the move in progress, or the last one; an empty Into
// when there was none.
func (w *Wallet) PQMoveStatus() (PQMoveView, error) {
	if err := w.requireOpen(); err != nil {
		return PQMoveView{}, err
	}
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	w.pq.mu.Unlock()
	if err != nil || store.Migration == nil {
		return PQMoveView{Sources: []PQMoveSourceStep{}}, err
	}
	m := store.Migration
	v := PQMoveView{Into: m.Into, Stage: m.Stage, Sources: []PQMoveSourceStep{}}
	var newest uint64
	for _, s := range m.Sources {
		v.Sources = append(v.Sources, PQMoveSourceStep{Address: s.Address, State: s.State, ValueWei: s.Value})
		newest = max(newest, s.Block)
	}
	if prl := w.node.Parallax(); prl != nil && newest > 0 {
		v.Confirmations = pq.Confirmations(newest, prl.BlockChain().CurrentBlock().NumberU64())
	}
	return v, nil
}

// moveStep takes the move one step further, as far as the chain allows
// now. The caller holds w.pq.mu, and saves the store.
func (w *Wallet) moveStep(sc *pqSendContext, store *pqStoreFile, password string) error {
	m := store.Migration
	if m == nil || m.Stage == MoveDone {
		w.releaseMoveHold()
		return nil
	}
	w.takeMoveHold()
	a, err := findPQ(store, m.Into)
	if err != nil {
		return err
	}
	entry, err := w.pqEntry(a)
	if err != nil {
		return err
	}
	account := util.HexToAddress(a.Address)

	// Where each source's transaction stands
	for i := range m.Sources {
		s := &m.Sources[i]
		if s.State != SourceSent && s.State != SourceMined {
			continue
		}
		r, err := sc.ec.TransactionReceipt(sc.ctx, util.HexToHash(s.TxHash))
		switch {
		case err == nil && r.Status != types.ReceiptStatusSuccessful:
			s.State, s.TxHash = SourceWaiting, "" // try again
		case err == nil:
			s.State, s.Block = SourceMined, r.BlockNumber.Uint64()
			if pq.IsFinal(s.Block, sc.head) {
				s.State = SourceFinal
			}
			// What its fee's margin left (an activation's mostly): moved too
			if bal, err := sc.ec.BalanceAt(sc.ctx, util.HexToAddress(s.Address), nil); err == nil &&
				bal.Cmp(new(big.Int).Mul(sc.price, big.NewInt(2*movePlainGas))) > 0 {
				s.State = SourceWaiting
			}
		case errors.Is(err, parallax.ErrNotFound) && s.State == SourceMined:
			s.State, s.Block = SourceSent, 0 // its block was replaced
		case !errors.Is(err, parallax.ErrNotFound):
			return err
		}
	}

	switch a.State {
	case PQCreated:
		return w.moveActivate(sc, store, a, &entry, password)
	case PQDeploying:
		// The rest waits for the deployed account's check (§7.3 step 4)
		if !m.Checked {
			r, err := sc.ec.TransactionReceipt(sc.ctx, util.HexToHash(a.DeployTx))
			if err != nil || r.Status != types.ReceiptStatusSuccessful {
				return nil
			}
			err = w.withSeed(a.SeedID, password, func(seed []byte) error {
				k, err := derivePQKeys(seed, a.ChainID, pq.Branch(a.Branch), a.Index, a.Generation)
				if err != nil {
					return err
				}
				defer k.wipe()
				return pq.PostDeployCheck(sc.ctx, sc.caller, account, k.AccountKeys, sc.chainID, crypto.PubkeyToAddress(k.Gas.PublicKey), sc.price, time.Now())
			})
			if err != nil {
				return err
			}
			m.Checked = true
		}
	case PQDeployed:
		m.Checked = true
	default:
		return ErrPQMoveSource
	}
	if m.Stage == MoveActivating {
		m.Stage = MoveMoving
	}

	// Each source waiting moves its balance, less the fee
	w.keyMu.Lock()
	for i := range m.Sources {
		s := &m.Sources[i]
		if s.State != SourceWaiting {
			continue
		}
		if err := w.moveSourceLocked(sc, s, account, password); err != nil {
			w.keyMu.Unlock()
			return err
		}
	}
	w.keyMu.Unlock()

	sent := !slices.ContainsFunc(m.Sources, func(s pqMoveSource) bool { return s.State == SourceWaiting })
	final := !slices.ContainsFunc(m.Sources, func(s pqMoveSource) bool { return s.State != SourceFinal })
	switch {
	case final && a.State == PQDeployed:
		m.Stage = MoveDone
		for _, s := range m.Sources {
			if !slices.ContainsFunc(store.Retired, func(r pqRetired) bool { return strings.EqualFold(r.Address, s.Address) }) {
				store.Retired = append(store.Retired, pqRetired{Address: s.Address, Into: m.Into, At: time.Now().Unix()})
			}
		}
		w.releaseMoveHold()
		logging.Info("Funds moved into a quantum-safe account: the old accounts are retired", "sources", len(m.Sources))
	case sent:
		m.Stage = MoveFinalizing
	}
	return nil
}

// moveActivate activates the account from a source: the first exposed
// one with a small amount, the rest following its check; or, all being
// unexposed, the first with everything, the others alongside (§7.3).
func (w *Wallet) moveActivate(sc *pqSendContext, store *pqStoreFile, a *pqAccount, entry *pq.Deployment, password string) error {
	m := store.Migration
	if m.Deployer != "" {
		if a.DeployTx != "" {
			return nil // sent: refreshAccount follows it
		}
		// It failed, or a reorganisation undid it: activated again
		for i := range m.Sources {
			if s := &m.Sources[i]; strings.EqualFold(s.Address, m.Deployer) && s.State != SourceFinal {
				s.State, s.TxHash, s.Value = SourceWaiting, "", ""
			}
		}
		m.Deployer, m.Checked = "", false
	}
	src := &m.Sources[0] // exposed ones sort first
	from := util.HexToAddress(src.Address)
	acc, err := w.find(from.Hex())
	if err != nil {
		return err
	}
	bal, err := sc.ec.BalanceAt(sc.ctx, from, nil)
	if err != nil {
		return err
	}
	cost, err := w.activationCost(sc.ctx, sc.ec, entry, a, from, sc.price)
	if err != nil {
		return err
	}
	// What the account starts with
	room := new(big.Int).Sub(bal, cost.fees)
	room.Sub(room, cost.float)
	var amount *big.Int
	if src.Exposed {
		total := new(big.Int)
		for _, s := range m.Sources {
			if b, err := sc.ec.BalanceAt(sc.ctx, util.HexToAddress(s.Address), nil); err == nil {
				total.Add(total, b)
			}
		}
		amount = smallFirst(total)
		if amount.Cmp(room) > 0 {
			amount = room
		}
	} else {
		amount = room
	}
	if amount.Cmp(minActivation) < 0 {
		return fmt.Errorf("%w: %s holds too little to activate the account", ErrInsufficientFee, from.Hex())
	}
	var gasAddr util.Address
	err = w.withSeed(a.SeedID, password, func(seed []byte) error {
		k, err := derivePQKeys(seed, a.ChainID, pq.Branch(a.Branch), a.Index, a.Generation)
		if err != nil {
			return err
		}
		defer k.wipe()
		gasAddr = crypto.PubkeyToAddress(k.Gas.PublicKey)
		return pq.PreDeployDryRun(sc.ctx, sc.caller, entry, k.AccountKeys, sc.chainID, big.NewInt(int64(a.Generation)), gasAddr, sc.price, time.Now())
	})
	if err != nil {
		return err
	}

	// The activation, the float with it, and with every source unexposed
	// the others' whole balances in the same round
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	nonce, err := sc.ec.PendingNonceAt(sc.ctx, from)
	if err != nil {
		return err
	}
	deploy, err := w.plainSend(sc, acc, password, types.NewTransaction(nonce, entry.Factory, amount, cost.deployGas, sc.price, cost.deployCall))
	if err != nil {
		return err
	}
	if a.Settings.FeeReserve {
		if _, err := w.plainSend(sc, acc, password, types.NewTransaction(nonce+1, gasAddr, cost.float, 21_000, sc.price, nil)); err != nil {
			logging.Warn("Failed to fund a quantum-safe account's fee reserve", "err", err)
		}
	}
	a.State, a.DeployTx = PQDeploying, deploy.Hash().Hex()
	m.Deployer = src.Address
	src.Value = amount.String()
	if src.Exposed {
		// Its remainder moves once the deployed account passed its check
		return nil
	}
	src.State, src.TxHash = SourceSent, deploy.Hash().Hex()
	m.Checked = true // backed by the dry run (§7.3)
	m.Stage = MoveMoving
	account := util.HexToAddress(a.Address)
	for i := range m.Sources[1:] {
		s := &m.Sources[i+1]
		if err := w.moveSourceLocked(sc, s, account, password); err != nil {
			return err
		}
	}
	return nil
}

// smallFirst is an exposed source's first transfer: min(1 LAX, max(0.01
// LAX, 1% of what moves)) (§7.3).
func smallFirst(total *big.Int) *big.Int {
	one := new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	v := new(big.Int).Div(total, big.NewInt(100))
	if v.Cmp(minActivation) < 0 {
		v.Set(minActivation)
	}
	if v.Cmp(one) > 0 {
		v.Set(one)
	}
	return v
}

// moveSourceLocked moves a source's balance, less its fee, to the
// account. The caller holds w.keyMu.
func (w *Wallet) moveSourceLocked(sc *pqSendContext, s *pqMoveSource, account util.Address, password string) error {
	from := util.HexToAddress(s.Address)
	acc, err := w.find(from.Hex())
	if err != nil {
		return err
	}
	bal, err := sc.ec.BalanceAt(sc.ctx, from, nil)
	if err != nil {
		return err
	}
	nonce, err := sc.ec.PendingNonceAt(sc.ctx, from)
	if err != nil {
		return err
	}
	if latest, err := sc.ec.NonceAt(sc.ctx, from, nil); err != nil || latest != nonce {
		return err // one of its transactions still waits: next time
	}
	fee := new(big.Int).Mul(sc.price, big.NewInt(movePlainGas))
	value := new(big.Int).Sub(bal, fee)
	if value.Sign() <= 0 {
		s.State = SourceFinal // nothing left to move
		return nil
	}
	tx, err := w.plainSend(sc, acc, password, types.NewTransaction(nonce, account, value, movePlainGas, sc.price, nil))
	if err != nil {
		return err
	}
	moved := decimalWei(s.Value)
	s.State, s.TxHash, s.Value = SourceSent, tx.Hash().Hex(), moved.Add(moved, value).String()
	return nil
}

// plainSend signs tx with a plain account's key, keeps it to send again
// and sends it. The caller holds w.keyMu.
func (w *Wallet) plainSend(sc *pqSendContext, acc wallet.Account, password string, tx *types.Transaction) (*types.Transaction, error) {
	signed, err := w.sign(acc, password, tx, sc.chainID)
	if err != nil {
		return nil, err
	}
	undo, err := w.recordPending(signed, acc.Address)
	if err != nil {
		return nil, err
	}
	if err := sc.ec.SendTransaction(sc.ctx, signed); err != nil {
		undo()
		return nil, fmt.Errorf("wallet: the node refused the transaction: %w", err)
	}
	return signed, nil
}

// takeMoveHold keeps the wallet from locking itself while a move runs
// (W4); releaseMoveHold lets it.
func (w *Wallet) takeMoveHold() {
	w.moveMu.Lock()
	defer w.moveMu.Unlock()
	if w.moveRelease == nil {
		w.moveRelease = w.Hold()
	}
}

func (w *Wallet) releaseMoveHold() {
	w.moveMu.Lock()
	defer w.moveMu.Unlock()
	if w.moveRelease != nil {
		w.moveRelease()
		w.moveRelease = nil
	}
}

// PQMoveRetired moves what reached a retired account later into the
// account it was moved into.
func (w *Wallet) PQMoveRetired(address, password string) (SentTx, error) {
	if err := w.requireOpen(); err != nil {
		return SentTx{}, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		return SentTx{}, err
	}
	defer done()
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return SentTx{}, err
	}
	i := slices.IndexFunc(store.Retired, func(r pqRetired) bool { return strings.EqualFold(r.Address, address) })
	if i < 0 {
		return SentTx{}, ErrPQNotRetired
	}
	a, err := findPQ(&store, store.Retired[i].Into)
	if err != nil {
		return SentTx{}, err
	}
	s := pqMoveSource{Address: util.HexToAddress(address).Hex(), State: SourceWaiting}
	w.keyMu.Lock()
	err = w.moveSourceLocked(sc, &s, util.HexToAddress(a.Address), password)
	w.keyMu.Unlock()
	if err != nil {
		return SentTx{}, err
	}
	if s.TxHash == "" {
		return SentTx{}, ErrPQRetiredEmpty
	}
	return SentTx{Hash: s.TxHash}, nil
}

// noteRetired notes the retired accounts for the views under w.mu.
func (w *Wallet) noteRetired(list []pqRetired) {
	m := make(map[string]string, len(list))
	for _, r := range list {
		m[strings.ToLower(r.Address)] = r.Into
	}
	w.pq.retired.Store(&m)
}

// noteSigned notes the plain accounts that signed a message here.
func (w *Wallet) noteSigned(list []string) {
	m := make(map[string]bool, len(list))
	for _, a := range list {
		m[strings.ToLower(a)] = true
	}
	w.pq.signed.Store(&m)
}

// signedHere reports whether addr signed a message here.
func (w *Wallet) signedHere(addr string) bool {
	if m := w.pq.signed.Load(); m != nil {
		return (*m)[strings.ToLower(addr)]
	}
	return false
}

// retiredInto is the quantum-safe account a retired account moved into,
// "" for one that isn't retired.
func (w *Wallet) retiredInto(addr string) string {
	if m := w.pq.retired.Load(); m != nil {
		return (*m)[strings.ToLower(addr)]
	}
	return ""
}

// noticeRetired tells the app of LAX that reached a retired account, once
// for each balance: "5 LAX arrived at your retired account Main. Move it".
func (w *Wallet) noticeRetired(sc *pqSendContext, retired []pqRetired) {
	for _, r := range retired {
		bal, err := sc.ec.BalanceAt(sc.ctx, util.HexToAddress(r.Address), nil)
		if err != nil || bal.Cmp(new(big.Int).Mul(sc.price, big.NewInt(movePlainGas))) <= 0 {
			continue
		}
		w.tell("retired:"+r.Address+":"+bal.String(), BackgroundEvent{Kind: "retired", Account: r.Into, Address: r.Address, ValueWei: bal.String()})
	}
}
