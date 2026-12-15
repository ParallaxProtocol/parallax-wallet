// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	parallax "github.com/ParallaxProtocol/parallax/v2"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/awnumar/memguard"
	"github.com/tyler-smith/go-bip39"
)

// Making quantum-safe accounts and getting their first funds in
// (docs/virtual-sphincsplus-spec.md §6.1, §16).
//
// An account is made by keys from its owner phrase, checked against the
// deployed verifier and dry-run through the real factory before anything
// is stored. It isn't deployed then: it is deployed by a payment from
// another of the user's accounts (§16.3), and receives only once that
// deployment is final.
//
// Lock order: w.pq.opMu → w.pq.mu → w.keyMu → w.mu → the session
// (pqstore.go). Keys are derived under keyMu; the node's checks, the
// relay services and signing run with at most w.pq.opMu held. One
// exception, as for every plain send (Send, Replace): sendKept holds
// keyMu across the node while it hands the paying account's kept
// transactions over, up to keptSendTimeout, so that no other send takes
// their nonces meanwhile; whatever waits for keyMu (a signature, an
// unlock) waits that long at most.

var (
	ErrPQNoDeployment = errors.New("wallet: quantum-safe accounts aren't available on this network yet")
	ErrPQAccountGap   = errors.New("wallet: the last 20 quantum-safe accounts of this recovery phrase are unused: use one of them first")
	ErrPQNotDeployed  = errors.New("wallet: the quantum-safe account isn't activated yet")
	ErrPQActivation   = errors.New("wallet: an activation pays at least 0.01 LAX")
	ErrPQCreateRaced  = errors.New("wallet: that account was added while this one was checked: try again")
	// ErrPQAlreadyActive: an activation found the account deployed already
	// (adoptIfDeployed), and brought its record up to date instead; or it
	// was activated before. ErrPQAlreadyWatch: so, with keys the phrase
	// doesn't give any more (rotated elsewhere): watch-only
	ErrPQAlreadyActive = errors.New("wallet: the quantum-safe account is active on the chain already")
	ErrPQAlreadyWatch  = errors.New("wallet: the quantum-safe account is active on the chain already, with keys changed elsewhere: it is watch-only here")
	// ErrPQDeploying: its activation was sent and waits for its block
	ErrPQDeploying = errors.New("wallet: this account's activation is on its way already")
	// ErrPQKeyMismatch: the keys its phrase gives now aren't those it was
	// made with (a fault then or now): nothing is sent to it
	ErrPQKeyMismatch = errors.New("wallet: this account's keys don't match what its recovery phrase gives: nothing was sent")
	// ErrPQDeprecated: its deployment-list entry was retired before it was
	// activated: it isn't deployed with what it lists. Whatever its address
	// holds stays its own: the account stays listed (it's never offered to
	// remove while its address holds a balance), and its phrase finds it
	// again (spec §17)
	ErrPQDeprecated = errors.New("wallet: this account's contracts were retired before it was activated")
	// ErrPQActivationCheck: the activation's dry run (spec §16.2 step 3)
	// failed with the account's keys: nothing was sent, and the account is
	// as it was
	ErrPQActivationCheck = errors.New("wallet: the activation's check failed, so nothing was sent")
)

// How many unused accounts may come in a row: restore's gap (spec §6.2,
// §18).
const pqGap = 20

// deployCostMultiple is how many times its deployment's cost an
// activation is suggested to bring in (spec §16.3's first-funds threshold).
const deployCostMultiple = 5

// minActivation is the least a payment from another account activates an
// account with.
var minActivation = new(big.Int).Div(new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil), big.NewInt(100)) // 0.01 LAX

// SetPQDeployments replaces the deployment list the wallet ships, for
// development chains and private devnets, and for tests. nil restores it.
func (w *Wallet) SetPQDeployments(l *pq.DeploymentList) {
	w.pqList.Store(l)
	// The history reads the accounts' events by it too
	if w.node != nil {
		w.node.pqList.Store(l)
	}
}

func (w *Wallet) pqDeployments() (*pq.DeploymentList, error) {
	if l := w.pqList.Load(); l != nil {
		return l, nil
	}
	// The development chain's genesis has the contracts (devchain.go)
	if w.node != nil && w.node.OnDevChainOrNext() {
		return pq.DevDeployments(devNetworkID)
	}
	return pq.Deployments()
}

// pqDeploymentList is the list the wallet uses, settable (pqaccount.go).
type pqDeploymentList = atomic.Pointer[pq.DeploymentList]

// pqChainID is the chain the node runs while it runs; else the one it
// will: the development chain's, or mainnet's.
func (w *Wallet) pqChainID() uint64 {
	if w.node != nil {
		if prl := w.node.Parallax(); prl != nil {
			return prl.BlockChain().Config().ChainID.Uint64()
		}
		if w.node.OnDevChainOrNext() {
			return devNetworkID
		}
	}
	return pq.MainnetChainID
}

// PQAvailable reports whether quantum-safe accounts can be made on the
// network the node runs (or will): whether the deployment list has an
// entry for it that isn't retired. Where they can't, create, restore and
// activation refuse with ErrPQNoDeployment, and the app offers none of
// them. The list ships empty for mainnet until its contracts are audited
// and deployed; the development chain has them in its genesis.
func (w *Wallet) PQAvailable() bool {
	if w.pqList.Load() == nil && w.node != nil && w.node.OnDevChainOrNext() {
		return true
	}
	l, err := w.pqDeployments()
	if err != nil {
		return false
	}
	_, err = l.Newest(w.pqChainID())
	return err == nil
}

// pqNode is the node, for the quantum-safe accounts: a client, the raw
// RPC for eth_call overrides, and the chain ID. close releases them.
func (w *Wallet) pqNode() (*client.Client, pq.Caller, *big.Int, func(), error) {
	stack, prl := w.node.Stack(), w.node.Parallax()
	if stack == nil || prl == nil {
		return nil, nil, nil, nil, ErrNodeStopped
	}
	if err := w.ready(); err != nil {
		return nil, nil, nil, nil, err
	}
	if _, err := prl.BlockChain().State(); err != nil {
		return nil, nil, nil, nil, ErrNodeSyncing
	}
	rc, err := stack.Attach()
	if err != nil {
		return nil, nil, nil, nil, err
	}
	ec := client.NewClient(rc)
	chainID := new(big.Int).Set(prl.BlockChain().Config().ChainID)
	return ec, pq.RPCCaller{C: rc}, chainID, func() { ec.Close() }, nil
}

// pqEntry finds an account's deployment-list entry.
func (w *Wallet) pqEntry(a *pqAccount) (pq.Deployment, error) {
	l, err := w.pqDeployments()
	if err != nil {
		return pq.Deployment{}, err
	}
	for _, e := range l.ForChain(a.ChainID) {
		if strings.EqualFold(e.Factory.Hex(), a.Factory) && strings.EqualFold(e.Verifier.Hex(), a.Verifier) {
			return e, nil
		}
	}
	return pq.Deployment{}, ErrPQNoDeployment
}

// ownerSeed is a phrase's 64-byte BIP-39 seed, in memory memguard locks;
// the caller destroys it. The caller holds w.keyMu.
func (w *Wallet) ownerSeed(seedID, password string) (*memguard.LockedBuffer, error) {
	_, s, _, err := w.seedFor(seedID, password)
	if err != nil {
		return nil, err
	}
	entropy, passphrase, err := openSeed(s, password)
	if err != nil {
		return nil, err
	}
	defer clear(entropy)
	defer clear(passphrase)
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return nil, err
	}
	// The words pass through a Go string, which can't be cleared (seed.go)
	return memguard.NewBufferFromBytes(bip39.NewSeed(mnemonic, string(passphrase))), nil
}

// pqKeys are an account's keys from its owner phrase's seed: the SLH-DSA
// key (made twice and compared), the ECDSA leg and the gas key.
type pqKeys struct {
	pq.AccountKeys
	Gas *ecdsa.PrivateKey
}

func (k *pqKeys) wipe() {
	if k.SLH != nil {
		k.SLH.Wipe()
	}
	zeroPrivateKey(k.Leg)
	zeroPrivateKey(k.Gas)
}

func derivePQKeys(seed []byte, chainID uint64, b pq.Branch, i, g uint32) (*pqKeys, error) {
	material, err := pq.SLHSeed(seed, chainID, b, i, g)
	if err != nil {
		return nil, err
	}
	defer clear(material)
	k := &pqKeys{}
	if k.SLH, err = pq.NewSLHKey(material); err != nil {
		return nil, err
	}
	derive := func(p []uint32, err error) (*ecdsa.PrivateKey, error) {
		if err != nil {
			return nil, err
		}
		return pq.DeriveECDSA(seed, p)
	}
	if k.Leg, err = derive(pq.ECDSALegPath(chainID, b, i, g)); err == nil {
		k.Gas, err = derive(pq.GasKeyPath(chainID, b, i))
	}
	if err != nil {
		k.wipe()
		return nil, err
	}
	return k, nil
}

// underKeyMu runs f holding w.keyMu, which is let go however f ends: a
// panic an engine pass recovers from (enginePass) included.
func (w *Wallet) underKeyMu(f func() error) error {
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	return f()
}

// withSeed runs f with an account's owner phrase's seed, derived under
// w.keyMu and destroyed afterwards. f runs without keyMu.
func (w *Wallet) withSeed(seedID, password string, f func(seed []byte) error) error {
	var buf *memguard.LockedBuffer
	err := w.underKeyMu(func() (err error) {
		buf, err = w.ownerSeed(seedID, password)
		return err
	})
	if err != nil {
		return err
	}
	defer buf.Destroy()
	return f(buf.Bytes())
}

// PQCreateRequest makes a quantum-safe account: under a new owner phrase
// (Words, from PQNewWords, typed back by the user) or one already in the
// wallet (SeedID, after the warning that it's only as safe as its
// weakest copy, spec §6.1).
type PQCreateRequest struct {
	Words      string `json:"words"`
	SeedID     string `json:"seedId"`
	Passphrase string `json:"passphrase"`
	Confirmed  bool   `json:"confirmed"`
	Name       string `json:"name"`
}

// PQNewWords makes a new owner phrase's 24 words, stored only once its
// account passes its checks (PQCreate). None are made where no account
// could be (PQAvailable): the user would write down a phrase for nothing.
func (w *Wallet) PQNewWords() ([]string, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	if !w.PQAvailable() {
		return nil, ErrPQNoDeployment
	}
	return w.NewSeedWords(24)
}

// PQCreateProgress is how far a PQCreate's checks have come, for the app
// to show: "signatures", Done of Total passed the deployed verifier; then
// "dryRun", the account's path tried through the real factory.
type PQCreateProgress struct {
	Stage string `json:"stage"`
	Done  int    `json:"done"`
	Total int    `json:"total"`
}

// SetPQCreateEmitter registers what hears of a PQCreate's progress.
func (w *Wallet) SetPQCreateEmitter(emit func(PQCreateProgress)) {
	w.pq.createEmit.Store(&emit)
}

func (w *Wallet) createProgress(p PQCreateProgress) {
	if emit := w.pq.createEmit.Load(); emit != nil {
		(*emit)(p)
	}
}

// PQCreate makes a quantum-safe account: its keys are derived, checked
// against the deployed verifier and dry-run through the real factory, and
// only then stored, with the new phrase if there is one. On any failure
// nothing is kept.
func (w *Wallet) PQCreate(req PQCreateRequest, password string) (PQAccountView, error) {
	if err := w.requireOpen(); err != nil {
		return PQAccountView{}, err
	}
	name, err := cleanName(req.Name)
	if err != nil {
		return PQAccountView{}, err
	}
	if (req.Words == "") == (req.SeedID == "") {
		return PQAccountView{}, errors.New("wallet: make an account from new words or a phrase in the wallet")
	}
	ec, caller, chainID, done, err := w.pqNode()
	if err != nil {
		return PQAccountView{}, err
	}
	defer done()
	list, err := w.pqDeployments()
	if err != nil {
		return PQAccountView{}, err
	}
	entry, err := list.Newest(chainID.Uint64())
	if err != nil {
		return PQAccountView{}, ErrPQNoDeployment
	}
	// Ends as the wallet locks, as every operation that derives the
	// accounts' keys with the password given does
	ctx, cancel, err := w.pqContext(3 * time.Minute)
	if err != nil {
		return PQAccountView{}, err
	}
	defer cancel()
	if err := entry.CheckCode(func(a util.Address) ([]byte, error) { return ec.CodeAt(ctx, a, nil) }); err != nil {
		return PQAccountView{}, err
	}
	price, err := w.pqPrice(ctx, ec)
	if err != nil {
		return PQAccountView{}, err
	}

	// One make at a time, so two never take the same number; the store's
	// lock is held only to pick it and, after the checks, to store the
	// account: the checks take seconds, and the accounts' engine and the
	// account list read the store meanwhile
	w.pq.createMu.Lock()
	defer w.pq.createMu.Unlock()
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	w.pq.mu.Unlock()
	if err != nil {
		return PQAccountView{}, err
	}

	// The next index for this phrase on this chain, across every entry
	// (spec §6.2), and the gap rule; a removed account's number stays taken
	index, reused, err := w.nextPQIndex(&store, req.SeedID, chainID.Uint64())
	if err != nil {
		return PQAccountView{}, err
	}

	// The seed: a new phrase's from its words, or a stored one's. Made
	// twice, and the keys derived from each, compared below: what's stored
	// is what the phrase gives (spec §5.4), checked again at activation
	words := strings.Join(strings.Fields(req.Words), " ")
	pass := ""
	if req.Words != "" {
		if len(strings.Fields(words)) != ownerSeedWords {
			return PQAccountView{}, ErrOwnerSeedLength
		}
		if pass, err = normPassphrase(req.Passphrase); err != nil {
			return PQAccountView{}, err
		}
	}
	makeSeed := func() (*memguard.LockedBuffer, error) {
		if req.Words != "" {
			raw, err := bip39.NewSeedWithErrorChecking(words, pass)
			if err != nil {
				return nil, ErrBadMnemonic
			}
			return memguard.NewBufferFromBytes(raw), nil
		}
		w.keyMu.Lock()
		defer w.keyMu.Unlock()
		return w.ownerSeed(req.SeedID, password)
	}
	seed, err := makeSeed()
	if err != nil {
		return PQAccountView{}, err
	}
	defer seed.Destroy()

	keys, err := pqCreateDerive(seed.Bytes(), chainID.Uint64(), pq.Own, index, 0)
	if err != nil {
		return PQAccountView{}, err
	}
	defer keys.wipe()
	again, err := makeSeed()
	if err != nil {
		return PQAccountView{}, err
	}
	keys2, err := pqCreateDerive(again.Bytes(), chainID.Uint64(), pq.Own, index, 0)
	again.Destroy()
	if err != nil {
		return PQAccountView{}, err
	}
	same := sameKeys(keys, keys2)
	keys2.wipe()
	if !same {
		// A fault in this computer, as a signing's would be: nothing signs
		// until the wallet restarts (spec §5.4)
		logging.Error("A quantum-safe account's keys came out differently twice: signing is off until restart")
		return PQAccountView{}, pq.ReportFault()
	}
	gasAddr := crypto.PubkeyToAddress(keys.Gas.PublicKey)
	now := time.Now()
	w.createProgress(PQCreateProgress{Stage: "signatures", Total: pq.LivenessChecks})
	progress := func(done int) {
		w.createProgress(PQCreateProgress{Stage: "signatures", Done: done, Total: pq.LivenessChecks})
	}
	if err := pq.LivenessCheckProgress(ctx, caller, &entry, keys.AccountKeys, pq.LivenessChecks, progress); err != nil {
		return PQAccountView{}, err
	}
	w.createProgress(PQCreateProgress{Stage: "dryRun"})
	account, err := entry.Predict(keys.PQKey(), keys.LegAddress(), big.NewInt(0))
	if err != nil {
		return PQAccountView{}, err
	}
	rec := pqAccount{
		Address: account.Hex(), Name: name, ChainID: chainID.Uint64(), Branch: uint8(pq.Own),
		Index: index, Generation: 0, Factory: entry.Factory.Hex(), Verifier: entry.Verifier.Hex(),
		PQKey: keys.PQKey(), ECDSASigner: keys.LegAddress().Hex(), GasKey: gasAddr.Hex(),
		State: PQCreated, Created: now.Unix(), Settings: pqSettings{FeeReserve: true},
	}
	// Deployed already (the phrase used elsewhere, or someone ran the
	// deployAndFund an earlier dry run showed its node): its nonce has
	// moved, so the dry run's intents can't run; checked as it is instead
	if deployed, err := w.adoptIfDeployed(ctx, ec, caller, chainID, entry, seed.Bytes(), &rec, price); err != nil {
		return PQAccountView{}, err
	} else if !deployed {
		if err := pq.PreDeployDryRun(ctx, caller, &entry, keys.AccountKeys, chainID, big.NewInt(0), gasAddr, price, now); err != nil {
			return PQAccountView{}, err
		}
	}

	// Everything passed: the phrase, then the account, unless its number
	// was taken meanwhile (a restore found it), or its phrase removed
	// (RemoveSeed holds the store's lock throughout, so it can't come
	// between this check and the save)
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	if store, err = w.loadPQLocked(); err != nil {
		return PQAccountView{}, err
	}
	if req.SeedID != "" && slices.ContainsFunc(store.Accounts, func(a pqAccount) bool {
		return a.SeedID == req.SeedID && a.ChainID == chainID.Uint64() && a.Branch == uint8(pq.Own) && a.Index == index
	}) {
		return PQAccountView{}, ErrPQCreateRaced
	}
	if req.SeedID != "" && !w.hasSeed(req.SeedID) {
		return PQAccountView{}, ErrPQCreateRaced
	}
	seedID := req.SeedID
	if req.Words != "" {
		err = w.underKeyMu(func() (err error) {
			seedID, err = w.storeOwnerSeed(req.Words, req.Passphrase, password, req.Confirmed)
			return err
		})
		if err != nil {
			return PQAccountView{}, err
		}
	}
	rec.SeedID, rec.Added = seedID, nextAdded()
	for _, a := range store.Accounts {
		if strings.EqualFold(a.Address, rec.Address) {
			return PQAccountView{}, fmt.Errorf("%w: %s", ErrAccountExists, rec.Address)
		}
	}
	store.Accounts = append(store.Accounts, rec)
	// A removed account made again is no longer a removed one
	if reused {
		store.Removed = slices.DeleteFunc(store.Removed, func(r pqRemoved) bool {
			return r.SeedID == seedID && r.ChainID == rec.ChainID && r.Branch == rec.Branch && r.Index == index
		})
	}
	if err := w.savePQLocked(store); err != nil {
		return PQAccountView{}, err
	}
	logging.Info("Created a quantum-safe account", "index", index)
	return w.pqView(rec, nil, nil), nil
}

// pqCreateDerive is how PQCreate derives an account's keys, each of the two
// times: a test has the second come out differently, as a fault would.
var pqCreateDerive = derivePQKeys

// sameKeys reports whether two derivations of an account's keys agree.
func sameKeys(a, b *pqKeys) bool {
	return bytes.Equal(a.SLH.Public(), b.SLH.Public()) && a.LegAddress() == b.LegAddress() &&
		crypto.PubkeyToAddress(a.Gas.PublicKey) == crypto.PubkeyToAddress(b.Gas.PublicKey)
}

// hasSeed reports whether the vault's labels still have phrase seedID.
func (w *Wallet) hasSeed(seedID string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.meta.Seeds[seedID]
	return ok
}

// nextPQIndex is the index a new account of phrase seedID ("" for a new
// phrase) takes on a chain: the one after its accounts', those removed
// included (their numbers stay taken), past any whose ECDSA leg is one of
// the wallet's plain accounts (legHeld). Where the last 20 are all unused,
// restore's gap (spec §6.2) would never reach one more: a removed account
// that was never activated is made again instead (reused), the lowest,
// the same keys and address as before; with none, ErrPQAccountGap.
func (w *Wallet) nextPQIndex(store *pqStoreFile, seedID string, chainID uint64) (index uint32, reused bool, err error) {
	if seedID == "" {
		return 0, false, nil
	}
	var mine []pqAccount
	for _, a := range store.Accounts {
		if a.SeedID == seedID && a.ChainID == chainID && a.Branch == uint8(pq.Own) {
			mine = append(mine, a)
		}
	}
	removed := removedFor(store, seedID, chainID, uint8(pq.Own))
	slices.SortFunc(removed, func(a, b pqAccount) int { return int(a.Index) - int(b.Index) })
	mine = append(mine, removed...)
	slices.SortFunc(mine, func(a, b pqAccount) int { return int(a.Index) - int(b.Index) })
	next := uint32(0)
	if len(mine) > 0 {
		next = mine[len(mine)-1].Index + 1
	}
	for next < pqMaxIndex && w.legHeld(seedID, chainID, next) {
		next++
	}
	if next >= pqMaxIndex {
		return 0, false, ErrPQAccountGap
	}
	if len(mine) < pqGap || slices.ContainsFunc(mine[len(mine)-pqGap:], pqUsed) {
		return next, false, nil
	}
	for _, r := range removed {
		if !pqUsed(r) && !w.legHeld(seedID, chainID, r.Index) {
			return r.Index, true, nil
		}
	}
	return 0, false, ErrPQAccountGap
}

// legHeld reports whether the ECDSA leg of phrase seedID's own account
// index (generation 0) is one of the wallet's plain accounts: a Ledger Live
// account of the phrase at its path (seed.go, pqLegPath), picked before
// the phrase made a quantum-safe account. Its key would sign for dApps
// too, and the account's two keys would be one.
func (w *Wallet) legHeld(seedID string, chainID uint64, index uint32) bool {
	p, err := pq.ECDSALegPath(chainID, pq.Own, index, 0)
	if err != nil {
		return false
	}
	path := p.String()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, ref := range w.meta.SeedOf {
		if ref.Seed == seedID && ref.Path == path {
			return true
		}
	}
	return false
}

// pqReceiveGas is a plain payment's gas to a quantum-safe account: 21,000
// and its receive(), cold, with room (spec §7.4: about 1,500 gas under
// transfer()); what a send to one not yet deployed is quoted at.
const pqReceiveGas = 30_000

// isOwnPQ reports whether addr is one of the wallet's quantum-safe
// accounts, deployed or not.
func (w *Wallet) isOwnPQ(addr util.Address) bool {
	list, err := w.pqAccounts()
	if err != nil {
		return false
	}
	return slices.ContainsFunc(list, func(a pqAccount) bool { return strings.EqualFold(a.Address, addr.Hex()) })
}

// pqUsed reports whether an account has had anything: deployed, or on
// its way (spec §18).
func pqUsed(a pqAccount) bool {
	return a.State != PQCreated
}

// pqID names an account to the frontend before its address may be shown.
func pqID(a pqAccount) string {
	return fmt.Sprintf("pq:%s:%d:%d:%d", a.SeedID, a.ChainID, a.Branch, a.Index)
}

// PQAccountView is a quantum-safe account as the frontend shows it.
type PQAccountView struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	SeedID     string `json:"seedId"`
	Index      uint32 `json:"index"`
	State      string `json:"state"`
	Address    string `json:"address"`
	BalanceWei string `json:"balanceWei"`
	// Restore is "cancel" for a restored account that must cancel
	// anything pending before it sends, "waiting" until that's final
	Restore string `json:"restore,omitempty"`
	// Drained: its gas key sent what the wallet can't account for (spec
	// §12.1), so its fee reserve isn't used or topped up, and payments go
	// through relay services until the user trusts it again
	// (PQTrustFeeReserve). DrainReason is DrainTakenOver or DrainUnexpected.
	Drained     bool   `json:"drained,omitempty"`
	DrainReason string `json:"drainReason,omitempty"`
	// FeeReserveWei is what its fee reserve (the gas key, a plain ECDSA
	// address outside the account's quantum-safe keys) holds: the user's,
	// bounded by about one payment's most fee (spec §12.1). "" when the node
	// can't tell
	FeeReserveWei string `json:"feeReserveWei"`
	// GasKey is the fee reserve's address, which PQFundReserve pays
	GasKey string `json:"gasKey"`
	// ReserveUnfunded: the fee reserve wasn't funded with the activation
	// (its transfer wasn't signed or sent, or another transaction took its
	// place), and nothing funded it since (pqAccount.ReserveUnfunded)
	ReserveUnfunded bool `json:"reserveUnfunded,omitempty"`
	// FeeReserveLow: the reserve, which is in use, holds less than one
	// payment's most fee at the current price, so a payment goes through a
	// relay service, or with none set up can't go (pq.err.feeReserve) until
	// it's funded (PQFundReserve). Known only when the node can tell
	FeeReserveLow bool `json:"feeReserveLow,omitempty"`
	// ReserveFunding: a transfer of the wallet's to the fee reserve, which
	// is in use (the activation's, or PQFundReserve's), is on its way:
	// followed until it's final, sent again should the pool lose it, or
	// cancelled and not yet final, which it may still win (floatComing);
	// or given up on behind a gap in its payer's nonces while this
	// computer's node still holds it, where it may still run (R71).
	// PQFundReserve refuses meanwhile (ErrPQReserveFull).
	// With FeeReserveLow, it isn't in a block yet: a payment's route reads
	// the reserve at the latest block
	ReserveFunding bool `json:"reserveFunding,omitempty"`
	// ReserveCancelling: with ReserveFunding, that transfer was cancelled
	// (Replace) and the cancel isn't final yet: it most likely won't
	// come, but it may still win until then, so the reserve can't be
	// funded again before (R67). A payment that the reserve can't pay goes
	// through a relay service meanwhile, as with none on its way
	ReserveCancelling bool `json:"reserveCancelling,omitempty"`
	// ReserveHeld: with ReserveFunding, that transfer was given up on
	// behind a gap in its payer's nonces and still waits in this
	// computer's node (R71): it isn't on its way, but may still go
	// through, so the reserve can't be funded again until it has or is
	// gone; payments the reserve can't pay go through a relay service
	// meanwhile
	ReserveHeld bool `json:"reserveHeld,omitempty"`
	// InWallet: a restore's dry run found it already in the wallet
	// (restorePreview), so there's nothing to pick it for
	InWallet bool `json:"inWallet,omitempty"`
}

// pqView is a's view, with its balance and its fee reserve's from
// balances (by lower-case address) when they're known; floor is the least
// a reserve in use sends one payment with (reserveFloor), nil when unknown.
func (w *Wallet) pqView(a pqAccount, balances map[string]*big.Int, floor *big.Int) PQAccountView {
	v := PQAccountView{ID: pqID(a), Name: a.Name, SeedID: a.SeedID, Index: a.Index, State: a.State, Address: a.Address, Restore: a.Restore,
		Drained: a.Drained, DrainReason: a.DrainReason, GasKey: a.GasKey}
	inUse := a.Settings.FeeReserve && !a.Drained && (a.State == PQDeploying || a.State == PQDeployed)
	v.ReserveUnfunded = a.ReserveUnfunded && inUse
	v.ReserveFunding = inUse && (floatComing(&a) || w.gapHeldFloat(pqID(a)))
	v.ReserveCancelling = inUse && floatCancelled(&a)
	v.ReserveHeld = inUse && !floatComing(&a) && w.gapHeldFloat(pqID(a))
	if b := balances[strings.ToLower(a.Address)]; b != nil {
		v.BalanceWei = b.String()
	}
	if b := balances[strings.ToLower(a.GasKey)]; a.GasKey != "" && b != nil {
		v.FeeReserveWei = b.String()
		v.FeeReserveLow = inUse && floor != nil && b.Cmp(floor) < 0
	}
	return v
}

// PQAccounts lists the quantum-safe accounts, with their balances and
// their fee reserves' when the node can tell.
func (w *Wallet) PQAccounts() ([]PQAccountView, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	list, err := w.pqAccounts()
	if err != nil {
		return nil, err
	}
	balances := map[string]*big.Int{}
	floors := map[string]*big.Int{} // by account ID
	if ec, _, _, done, err := w.pqNode(); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		for _, a := range list {
			for _, addr := range []string{a.Address, a.GasKey} {
				if addr == "" {
					continue
				}
				if b, err := ec.BalanceAt(ctx, util.HexToAddress(addr), nil); err == nil {
					balances[strings.ToLower(addr)] = b
				}
			}
		}
		var price *big.Int
		for _, a := range list {
			if !a.Settings.FeeReserve || a.Drained || (a.State != PQDeploying && a.State != PQDeployed) {
				continue
			}
			if price == nil {
				if price, err = w.pqPrice(ctx, ec); err != nil {
					break
				}
			}
			if entry, err := w.pqEntry(&a); err == nil {
				if f, err := reserveFloor(&entry, price); err == nil {
					floors[pqID(a)] = f
				}
			}
		}
		cancel()
		done()
	}
	out := make([]PQAccountView, 0, len(list))
	for _, a := range list {
		out = append(out, w.pqView(a, balances, floors[pqID(a)]))
	}
	return out, nil
}

// findPQ finds an account by its ID in a store.
func findPQ(s *pqStoreFile, id string) (*pqAccount, error) {
	for i := range s.Accounts {
		if pqID(s.Accounts[i]) == id {
			return &s.Accounts[i], nil
		}
	}
	return nil, ErrUnknownPQ
}

// pqPrice is the policy price (spec §11.4): eth_gasPrice, raised only
// to the 25th percentile of what non-miners paid in the last 144 blocks.
func (w *Wallet) pqPrice(ctx context.Context, ec *client.Client) (*big.Int, error) {
	base, err := ec.SuggestGasPrice(ctx)
	if err != nil {
		return nil, err
	}
	var samples []pq.BlockSample
	if prl := w.node.Parallax(); prl != nil {
		bc := prl.BlockChain()
		head := bc.CurrentBlock()
		signer := types.LatestSignerForChainID(bc.Config().ChainID)
		for n := head.NumberU64(); n > 0 && head.NumberU64()-n < pq.FeeWindowBlocks; n-- {
			b := bc.GetBlockByNumber(n)
			if b == nil {
				break
			}
			s := pq.BlockSample{Miner: b.Coinbase()}
			for _, tx := range b.Transactions() {
				if from, err := types.Sender(signer, tx); err == nil {
					s.Txs = append(s.Txs, pq.TxSample{From: from, GasPrice: tx.GasPrice()})
				}
			}
			samples = append([]pq.BlockSample{s}, samples...)
		}
	}
	return pq.PolicyPrice(base, samples)
}

// oneCallRoom is the callsGas a one-call intent is priced with before its
// call is known.
const oneCallRoom = 100_000

// floatCallGas is the callsGas each call after the first is given in the
// largest intent (floatGas): a LAX payment to an account already on chain,
// cold, costs about 12,700 with callsGasMargin, rounded up.
const floatCallGas = 15_000

// oneCallGas is the gas a one-call intent reserves (G, with room for its
// call): the least the gas key sends a payment with (reserveFloor).
func oneCallGas(e *pq.Deployment) (uint64, error) {
	return intentGas(e, 1)
}

// floatGas is the gas the largest intent the gas key submits reserves (G,
// spec §12.1): a full queue, the payment that joins it and the float's own
// top-up, in one batch. A payment to an account that doesn't exist yet
// costs 25,000 more than floatCallGas allows, so a full queue of those can
// still need a relay service.
func floatGas(e *pq.Deployment) (uint64, error) {
	return intentGas(e, maxQueue+2)
}

// intentGas is G for n calls: the first with oneCallRoom, the others with
// floatCallGas.
func intentGas(e *pq.Deployment, n int) (uint64, error) {
	calls := make([]pq.Call, n)
	for i := range calls {
		calls[i] = pq.Call{Value: new(big.Int)}
	}
	in := &pq.Intent{Calls: calls, RefundReceiver: util.Address{1}}
	l, err := pq.ExecuteCalldataLen(in, true)
	if err != nil {
		return 0, err
	}
	callsGas := uint64(oneCallRoom + floatCallGas*(n-1))
	return pq.TotalGas(callsGas, e.VerifyGasBound, pq.BaseGas(l, pq.PayeeOrigin), 0, calls)
}

// pqFloat is F, what the gas key holds (spec §12.1): the largest intent's
// up-front cost (floatGas) at the policy's maxGasPrice, so that even a
// full queue goes out through it.
func pqFloat(e *pq.Deployment, price *big.Int) (*big.Int, error) {
	g, err := floatGas(e)
	if err != nil {
		return nil, err
	}
	return new(big.Int).Mul(pq.IntentMaxGasPrice(price, nil), new(big.Int).SetUint64(g)), nil
}

// reserveFloor is the least the gas key submits a one-call intent with at
// the policy price (routeAPossible): below it, the fee reserve sends
// nothing, and a payment goes through a relay service.
func reserveFloor(e *pq.Deployment, price *big.Int) (*big.Int, error) {
	g, err := oneCallGas(e)
	if err != nil {
		return nil, err
	}
	return new(big.Int).Mul(price, new(big.Int).SetUint64(g)), nil
}

// PQRefresh brings the quantum-safe accounts up to date with the chain:
// a deployment is checked once final, intents are followed, the queue
// goes out. It needs the wallet unlocked: these sign. It runs under
// w.pq.opMu, one account at a time on a copy of it, and writes back what
// changed of each (pqCommit) as it's done with it: the store's lock is
// never held while it asks the node or a relay service, or signs. The
// wallet locking ends it (pqContext): nothing more is signed then.
func (w *Wallet) PQRefresh(password string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	// The accounts to itself first, then its time and the chain's price
	// and head: what it waited for takes nothing from them
	w.pq.opMu.Lock()
	defer w.pq.opMu.Unlock()
	sc, done, err := w.pqOperation(3 * time.Minute)
	if err != nil {
		return err
	}
	defer done()
	ctx := sc.ctx
	sc.engine = true

	accounts, err := w.pqAccounts()
	if err != nil {
		return err
	}
	var errs []error
	for _, acct := range accounts {
		if err := stillOn(ctx); err != nil {
			errs = append(errs, err)
			break
		}
		if acct.ChainID != sc.chainID.Uint64() {
			continue
		}
		a := cloneAccount(acct)
		id := pqID(a)
		err := w.refreshAccount(ctx, sc.ec, sc.caller, sc.chainID, sc.price, sc.head, &a, password)
		// The fee reserve's transfer, after the activation it may follow
		if err == nil {
			err = w.followFloat(ctx, sc.ec, sc.head, &a)
		}
		if err == nil && a.ReserveUnfunded && a.State == PQDeployed {
			err = w.noteReserveFunded(ctx, sc.ec, sc.price, &a)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
		} else if a.State == PQDeployed {
			entry, err := w.pqEntry(&a)
			if err == nil {
				err = w.trackIntents(sc, &a, &entry, password)
			}
			if err == nil && a.Restore != "" {
				// Ends the wait once its cancel is final; waits on a cancel
				// kept that the record couldn't note
				_ = w.restoreBlock(&a)
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", id, err))
			}
		}
		// Removed meanwhile: nothing of it is kept
		if err := w.pqCommit(id, acct, a); err != nil && !errors.Is(err, ErrUnknownPQ) {
			errs = append(errs, fmt.Errorf("%s: %w", id, err))
		}
	}
	// Cut short (the wallet locked, the time up): said so, whatever of it
	// went through
	if err := stillOn(ctx); err != nil && !slices.ContainsFunc(errs, func(e error) bool { return errors.Is(e, err) }) {
		errs = append(errs, err)
	}
	// What the gas keys may need sent again while locked, as it is now
	go w.BackgroundRefresh()
	return errors.Join(errs...)
}

func (w *Wallet) refreshAccount(ctx context.Context, ec *client.Client, caller pq.Caller, chainID, price *big.Int, head uint64, a *pqAccount, password string) error {
	if a.State != PQDeploying {
		return nil
	}
	entry, err := w.pqEntry(a)
	if err != nil {
		return err
	}
	return w.followDeployment(ctx, ec, caller, chainID, price, head, &entry, a, password)
}

// resetDeployment takes an account whose activation came to nothing back
// to waiting for one. Its fee reserve's transfer, the activation's second
// transaction, isn't sent again either: the next activation brings one.
func resetDeployment(a *pqAccount) {
	a.State = PQCreated
	clearDeployment(a)
	clearFloat(a)
	a.ReserveUnfunded = false
}

// clearFloat forgets a fee-reserve transfer (pqAccount.FloatTx).
func clearFloat(a *pqAccount) {
	a.FloatTx, a.FloatFrom, a.FloatNonce, a.FloatRaw, a.FloatGap = "", "", 0, nil, 0
}

// followFloat follows a fee-reserve transfer of the wallet's (FloatTx)
// from its paying account: once that account's nonce at a final depth is
// past it, it's done, and the reserve counts as funded if it ran, as
// unfunded if another transaction took its nonce (a cancel). Until then,
// gone from the pool with nothing waiting at its nonce, it's sent again,
// as an activation is (deploymentMissing), and only the transaction kept;
// not while the reserve is set aside or off (Drained, Settings.FeeReserve),
// though it's still followed. One that can't come (cancelled, its cancel
// gone from the pool too; or waiting behind a gap in the paying account's
// nonces for keptGapBlocks) is given up on: the reserve counts as
// unfunded, and can be funded again.
func (w *Wallet) followFloat(ctx context.Context, ec *client.Client, head uint64, a *pqAccount) error {
	if a.FloatTx == "" || a.FloatFrom == "" {
		return nil
	}
	from := util.HexToAddress(a.FloatFrom)
	if at, ok := pq.ExpiryCheckHeight(head, w.finalDepth()); ok {
		used, err := ec.NonceAt(ctx, from, new(big.Int).SetUint64(at))
		if err != nil {
			return err
		}
		if used > a.FloatNonce {
			r, err := ec.TransactionReceipt(ctx, util.HexToHash(a.FloatTx))
			if err != nil && !errors.Is(err, parallax.ErrNotFound) {
				return err
			}
			ran := err == nil && r.Status == types.ReceiptStatusSuccessful && r.BlockNumber.Uint64() <= at
			a.ReserveUnfunded = !ran
			clearFloat(a)
			if !ran {
				logging.Info("A quantum-safe account's fee-reserve transfer didn't run: the reserve isn't funded", "index", a.Index)
			}
			return nil
		}
	}
	used, err := ec.NonceAt(ctx, from, new(big.Int).SetUint64(head))
	if err != nil || used > a.FloatNonce {
		return err // in a block, not yet final
	}
	pending, err := ec.PendingNonceAt(ctx, from)
	if err != nil {
		return err
	}
	gaveUp := behindGap(&a.FloatGap, pending, a.FloatNonce, head)
	if pending > a.FloatNonce {
		return nil // waiting at its nonce (it, or another of the account's)
	}
	if len(a.FloatRaw) == 0 || gaveUp {
		// Cancelled (Replace), and the cancel gone from the pool too; or
		// behind a transaction of the paying account's that's gone, which
		// the pool may still hold (gapHolds)
		logging.Info("A quantum-safe account's fee-reserve transfer won't come: the reserve isn't funded", "index", a.Index, "gap", gaveUp)
		if gaveUp {
			w.noteGapHeld(pqID(*a), a.FloatFrom, a.FloatNonce, a.FloatTx, true)
		}
		a.ReserveUnfunded = true
		clearFloat(a)
		return nil
	}
	if a.Drained || !a.Settings.FeeReserve {
		return nil // nothing more goes to a gas key set aside
	}
	tx := new(types.Transaction)
	if err := tx.UnmarshalBinary(a.FloatRaw); err != nil || tx.Hash().Hex() != a.FloatTx || tx.Nonce() != a.FloatNonce {
		logging.Warn("A quantum-safe account's fee-reserve transfer can't be sent again", "index", a.Index)
		a.FloatRaw = nil
		return nil
	}
	if err := ec.SendTransaction(ctx, tx); err != nil {
		logging.Debug("Couldn't send a quantum-safe account's fee-reserve transfer again", "err", err)
	}
	return nil
}

// keptGapBlocks is how long a kept activation or fee-reserve transfer
// waits behind a gap in its paying account's nonces before it's given up
// on (behindGap): about an hour. The gap is an earlier plain transaction
// of that account gone from the pool (a restart: the node keeps no
// journal), which nothing sends again; peers that still hold it may bring
// it back meanwhile.
const keptGapBlocks = 6

// behindGap notes in gap (pqAccount.DeployGap, FloatGap) whether a kept
// transaction at nonce waits behind a gap in its paying account's nonces,
// pending being that account's next nonce in the pool: one past the head
// it was first seen so, 0 once it isn't. It reports whether it has waited
// so keptGapBlocks.
func behindGap(gap *uint64, pending, nonce, head uint64) bool {
	if pending >= nonce {
		*gap = 0
		return false
	}
	if *gap == 0 {
		*gap = head + 1
	}
	return head+1 >= *gap+keptGapBlocks
}

// gapHolds are the activations and fee-reserve transfers given up on
// behind a gap in their paying account's nonces (behindGap) that the
// node's pool may still hold, queued (R51). They aren't sent again, but
// whatever fills the gap, a payment of the paying account's at that nonce,
// lets them run: so while one is still in the pool, nothing more is signed
// from its payer for an activation or a reserve's funding (a second one
// would pay twice: ErrPQPayerHeld), a held reserve transfer's account
// isn't funded again from any account (R71), and its account isn't
// removed (it would be activated or funded out of sight: ErrPQRemoveHeld).
// Memory only: the node keeps no journal, so a
// restart of the app, which restarts it, empties its pool and them.
type gapHolds struct {
	mu   sync.Mutex
	list []gapHeld
}

// gapHeld is one given up on: account id's activation, or its fee-reserve
// transfer (float), from from at nonce, by hash.
type gapHeld struct {
	id    string
	from  util.Address
	nonce uint64
	hash  util.Hash
	float bool
}

// noteGapHeld notes a kept transaction given up on behind a gap: account
// id's fee-reserve transfer when float, its activation otherwise.
func (w *Wallet) noteGapHeld(id, from string, nonce uint64, hash string, float bool) {
	if from == "" || hash == "" {
		return
	}
	h := gapHeld{id: id, from: util.HexToAddress(from), nonce: nonce, hash: util.HexToHash(hash), float: float}
	w.pq.held.mu.Lock()
	defer w.pq.held.mu.Unlock()
	if !slices.Contains(w.pq.held.list, h) {
		w.pq.held.list = append(w.pq.held.list, h)
	}
}

// gapHeldWhere reports whether one given up on behind a gap that match
// says is still in the node's pool, forgetting those no longer there (in
// a block, dropped, or the node stopped).
func (w *Wallet) gapHeldWhere(match func(gapHeld) bool) bool {
	w.pq.held.mu.Lock()
	defer w.pq.held.mu.Unlock()
	if len(w.pq.held.list) == 0 {
		return false
	}
	var pool interface{ Has(util.Hash) bool }
	if w.node != nil {
		if prl := w.node.Parallax(); prl != nil {
			pool = prl.TxPool()
		}
	}
	w.pq.held.list = slices.DeleteFunc(w.pq.held.list, func(h gapHeld) bool { return pool == nil || !pool.Has(h.hash) })
	return slices.ContainsFunc(w.pq.held.list, match)
}

// gapHeldFloat reports whether account id's fee-reserve transfer, given
// up on behind a gap, may still run: it may still fund the reserve, so a
// second isn't signed meanwhile, from any account (R71).
func (w *Wallet) gapHeldFloat(id string) bool {
	return w.gapHeldWhere(func(h gapHeld) bool { return h.id == id && h.float })
}

// gapHeldFrom reports whether an activation or fee-reserve transfer from
// the paying account from, given up on behind a gap, may still run.
func (w *Wallet) gapHeldFrom(from util.Address) bool {
	return w.gapHeldWhere(func(h gapHeld) bool { return h.from == from })
}

// gapHeldFor reports whether account id's activation or fee-reserve
// transfer, given up on behind a gap, may still run.
func (w *Wallet) gapHeldFor(id string) bool {
	return w.gapHeldWhere(func(h gapHeld) bool { return h.id == id })
}

// noteReserveFunded clears an account's ReserveUnfunded once its fee
// reserve holds what one payment takes (reserveFloor): funded from
// elsewhere, or by a payment's top-up through a relay service.
func (w *Wallet) noteReserveFunded(ctx context.Context, ec *client.Client, price *big.Int, a *pqAccount) error {
	entry, err := w.pqEntry(a)
	if err != nil {
		return err
	}
	floor, err := reserveFloor(&entry, price)
	if err != nil {
		return err
	}
	bal, err := ec.BalanceAt(ctx, util.HexToAddress(a.GasKey), nil)
	if err != nil {
		return err
	}
	if bal.Cmp(floor) >= 0 {
		a.ReserveUnfunded = false
	}
	return nil
}

// clearDeployment forgets an account's activation transaction.
func clearDeployment(a *pqAccount) {
	a.DeployTx, a.DeployFrom, a.DeployNonce, a.DeployRaw, a.DeployGap = "", "", 0, nil, 0
}

// followDeployment follows an activation in flight (PQDeploying, spec
// §16.3): final, the account is checked and deployed; failed, back to
// waiting for its activation. Its transaction is an ordinary one of the
// paying account, which the user may speed up or cancel (Replace, here or
// in another wallet), and which a restart or a reorg can take out of the
// pool. So with no receipt for DeployTx, the chain at head says what
// became of it (deploymentMissing): deployed by a replacement of ours,
// followed as it; deployed by someone else, taken as restore takes it;
// its nonce used by something else, back to waiting; still to come, sent
// again.
func (w *Wallet) followDeployment(ctx context.Context, ec *client.Client, caller pq.Caller, chainID, price *big.Int, head uint64, entry *pq.Deployment, a *pqAccount, password string) error {
	// A record from before the paying account and nonce were kept: read
	// from the pool, while the transaction waits there
	if a.DeployFrom == "" {
		w.fillDeployment(ctx, ec, chainID, a)
	}
	for range 2 {
		r, err := ec.TransactionReceipt(ctx, util.HexToHash(a.DeployTx))
		switch {
		case err == nil && r.Status != types.ReceiptStatusSuccessful:
			logging.Warn("A quantum-safe account's activation failed", "index", a.Index, "tx", a.DeployTx)
			resetDeployment(a)
			return nil
		case err == nil && r.BlockNumber.Uint64() > head:
			return nil // in a block past the head this pass reads
		case err == nil:
			if !pq.IsFinal(r.BlockNumber.Uint64(), head, w.finalDepth()) {
				return nil
			}
			return w.deploymentFinal(ctx, ec, caller, chainID, price, entry, a, r.BlockNumber.Uint64(), password)
		case !errors.Is(err, parallax.ErrNotFound):
			return err
		}
		next, err := w.deploymentMissing(ctx, ec, caller, chainID, price, head, entry, a, password)
		if err != nil || next == "" {
			return err
		}
		// Ours, sped up: followed by the transaction that ran
		a.DeployTx = next
	}
	return nil
}

// deploymentFinal checks an account whose activation is final, at block:
// genuine account code, and the account's own check with the phrase's keys
// (spec §16.2 step 4). Only then is it deployed. Deployed before it by
// someone else (the factory's event names another transaction), the
// activation only funded it: taken as restore takes it (adoptIfDeployed),
// its keys perhaps changed elsewhere, anything signed elsewhere cancelled
// first.
func (w *Wallet) deploymentFinal(ctx context.Context, ec *client.Client, caller pq.Caller, chainID, price *big.Int, entry *pq.Deployment, a *pqAccount, block uint64, password string) error {
	account := util.HexToAddress(a.Address)
	code, err := ec.CodeAt(ctx, account, nil)
	if err != nil {
		return err
	}
	if !entry.IsAccountCode(code) {
		return fmt.Errorf("wallet: no genuine account at %s after its deployment", account.Hex())
	}
	tx, _, found, err := deployedBy(ctx, ec, entry, account, new(big.Int).SetUint64(block))
	if err != nil {
		return err
	}
	if !found || !strings.EqualFold(tx.Hash().Hex(), a.DeployTx) {
		var adopted bool
		err = w.withSeed(a.SeedID, password, func(seed []byte) error {
			var err error
			adopted, err = w.adoptIfDeployed(ctx, ec, caller, chainID, *entry, seed, a, price)
			return err
		})
		if err == nil && adopted {
			logging.Info("A quantum-safe account's activation found it deployed by another transaction", "index", a.Index, "state", a.State)
		}
		return err
	}
	err = w.withSeed(a.SeedID, password, func(seed []byte) error {
		k, err := derivePQKeys(seed, a.ChainID, pq.Branch(a.Branch), a.Index, a.Generation)
		if err != nil {
			return err
		}
		defer k.wipe()
		return pq.PostDeployCheck(ctx, caller, account, k.AccountKeys, chainID, crypto.PubkeyToAddress(k.Gas.PublicKey), price, time.Now())
	})
	if err != nil {
		return err
	}
	a.State, a.DeployedBlock = PQDeployed, block
	clearDeployment(a)
	logging.Info("A quantum-safe account is activated", "index", a.Index)
	return nil
}

// deploymentMissing works out what became of an activation whose
// transaction (DeployTx) has no receipt, from the chain at head: the hash
// of the transaction of ours that deployed it (a speed-up) to follow, or
// "" with a changed as it says.
func (w *Wallet) deploymentMissing(ctx context.Context, ec *client.Client, caller pq.Caller, chainID, price *big.Int, head uint64, entry *pq.Deployment, a *pqAccount, password string) (string, error) {
	at := new(big.Int).SetUint64(head)
	account := util.HexToAddress(a.Address)
	code, err := ec.CodeAt(ctx, account, at)
	if err != nil {
		return "", err
	}
	if entry.IsAccountCode(code) {
		// Deployed by another transaction: the factory's event says which
		tx, block, found, err := deployedBy(ctx, ec, entry, account, at)
		if err != nil {
			return "", err
		}
		if found {
			if from, err := types.Sender(types.LatestSignerForChainID(chainID), tx); err == nil && a.DeployFrom != "" &&
				strings.EqualFold(from.Hex(), a.DeployFrom) && tx.Nonce() == a.DeployNonce {
				return tx.Hash().Hex(), nil
			}
			if !pq.IsFinal(block, head, w.finalDepth()) {
				return "", nil
			}
		}
		// Someone else's: the phrase on another computer, or whoever ran
		// what a dry run showed its node. Taken as restore takes it, and
		// any intent signed elsewhere cancelled before a payment
		var adopted bool
		err = w.withSeed(a.SeedID, password, func(seed []byte) error {
			var err error
			adopted, err = w.adoptIfDeployed(ctx, ec, caller, chainID, *entry, seed, a, price)
			return err
		})
		if err == nil && adopted {
			logging.Info("A quantum-safe account being activated was deployed by another transaction", "index", a.Index, "state", a.State)
		}
		return "", err
	}
	if a.DeployFrom == "" {
		// Nothing to follow it by, nor to send again: gone from the pool
		logging.Warn("A quantum-safe account's activation is gone: it can be activated again", "index", a.Index)
		resetDeployment(a)
		return "", nil
	}
	from := util.HexToAddress(a.DeployFrom)
	used, err := ec.NonceAt(ctx, from, at)
	if err != nil {
		return "", err
	}
	if used > a.DeployNonce {
		// Its nonce went to another transaction (a cancel, or a
		// replacement that didn't deploy it): no activation, once that's
		// final, as a shallow reorganisation could still bring the
		// activation back in its place
		final, ok := pq.ExpiryCheckHeight(head, w.finalDepth())
		if !ok {
			return "", nil
		}
		usedFinal, err := ec.NonceAt(ctx, from, new(big.Int).SetUint64(final))
		if err != nil || usedFinal <= a.DeployNonce {
			return "", err
		}
		logging.Info("A quantum-safe account's activation was cancelled or replaced: it can be activated again", "index", a.Index)
		resetDeployment(a)
		return "", nil
	}
	pending, err := ec.PendingNonceAt(ctx, from)
	if err != nil {
		return "", err
	}
	gaveUp := behindGap(&a.DeployGap, pending, a.DeployNonce, head)
	if pending > a.DeployNonce {
		// Something waits at its nonce: the activation, a replacement of
		// it, or another payment of the account's, which isn't pushed out
		return "", nil
	}
	if gaveUp {
		// Behind an earlier transaction of the paying account that's gone
		// from the pool and the chain, which nothing sends again: it would
		// wait for good. Back to waiting for an activation, which can be
		// removed or activated again. Should the earlier one come back and
		// this activation run after it, an activation then finds the
		// account deployed and takes it as restore does (adoptIfDeployed).
		// Still in the pool, whatever fills the gap runs it: noted, so
		// that its payer pays no second activation, nor is the account
		// removed, meanwhile (gapHolds)
		logging.Warn("A quantum-safe account's activation waits behind a payment of its paying account that's gone: it can be activated again", "index", a.Index)
		w.noteGapHeld(pqID(*a), a.DeployFrom, a.DeployNonce, a.DeployTx, false)
		if a.FloatTx != "" && strings.EqualFold(a.FloatFrom, a.DeployFrom) {
			w.noteGapHeld(pqID(*a), a.FloatFrom, a.FloatNonce, a.FloatTx, true)
		}
		resetDeployment(a)
		return "", nil
	}
	if len(a.DeployRaw) == 0 {
		// Cancelled (Replace), and the cancel gone from the pool too
		logging.Info("A cancelled quantum-safe account activation is gone: it can be activated again", "index", a.Index)
		resetDeployment(a)
		return "", nil
	}
	// Dropped from the pool (a restart: the node keeps no journal): sent
	// again, only the transaction followed
	tx := new(types.Transaction)
	if err := tx.UnmarshalBinary(a.DeployRaw); err != nil {
		resetDeployment(a)
		return "", nil
	}
	if !strings.EqualFold(tx.Hash().Hex(), a.DeployTx) || tx.Nonce() != a.DeployNonce {
		logging.Warn("A quantum-safe account's kept activation isn't the one followed: not sent again", "index", a.Index)
		a.DeployRaw = nil
		return "", nil
	}
	if err := ec.SendTransaction(ctx, tx); err != nil {
		logging.Debug("Couldn't send a quantum-safe account's activation again", "err", err)
	}
	return "", nil
}

// fillDeployment reads the paying account, nonce and transaction of an
// activation from the node, while it waits in the pool.
func (w *Wallet) fillDeployment(ctx context.Context, ec *client.Client, chainID *big.Int, a *pqAccount) {
	tx, pending, err := ec.TransactionByHash(ctx, util.HexToHash(a.DeployTx))
	if err != nil || !pending {
		return
	}
	from, err := types.Sender(types.LatestSignerForChainID(chainID), tx)
	if err != nil {
		return
	}
	raw, err := tx.MarshalBinary()
	if err != nil {
		return
	}
	a.DeployFrom, a.DeployNonce, a.DeployRaw = from.Hex(), tx.Nonce(), raw
}

// deployedBy is the transaction that deployed account, by the factory's
// AccountDeployed event up to block at, and the block it's in.
func deployedBy(ctx context.Context, ec *client.Client, entry *pq.Deployment, account util.Address, at *big.Int) (*types.Transaction, uint64, bool, error) {
	logs, err := ec.FilterLogs(ctx, parallax.FilterQuery{
		FromBlock: big.NewInt(0), ToBlock: at,
		Addresses: []util.Address{entry.Factory},
		Topics:    [][]util.Hash{{pq.FactoryABI.Events["AccountDeployed"].ID}, {util.BytesToHash(account.Bytes())}},
	})
	if err != nil || len(logs) == 0 {
		return nil, 0, false, err
	}
	l := logs[len(logs)-1]
	tx, err := ec.TransactionInBlock(ctx, l.BlockHash, l.TxIndex)
	if err != nil {
		return nil, 0, false, err
	}
	return tx, l.BlockNumber, true, nil
}

// adoptIfDeployed checks whether account a, not yet activated by this
// wallet, has genuine account code at its address already, and if so
// brings its record up to date as a restore does (resolve, adoptRestored):
// its keys from signer(), the generation the phrase has them at,
// watch-only when it has none; anything signed elsewhere cancelled before
// a payment (RestoreCancel). One with the phrase's keys must pass the
// deployed account's check (PostDeployCheck), which runs on a nonce no
// real account reaches, before it is kept. It reports whether it was
// deployed.
func (w *Wallet) adoptIfDeployed(ctx context.Context, ec *client.Client, caller pq.Caller, chainID *big.Int, entry pq.Deployment, seed []byte, a *pqAccount, price *big.Int) (bool, error) {
	account := util.HexToAddress(a.Address)
	code, err := ec.CodeAt(ctx, account, nil)
	if err != nil {
		return false, err
	}
	if !entry.IsAccountCode(code) {
		return false, nil
	}
	s := &restoreScan{ctx: ctx, ec: ec, caller: caller, chainID: chainID.Uint64(), entries: []pq.Deployment{entry}, w: w}
	got, err := s.resolve(seed, found{branch: pq.Branch(a.Branch), index: a.Index, entry: entry, address: account, deployed: true})
	if err != nil {
		return false, err
	}
	if err := postDeployCheck(ctx, caller, chainID, seed, got, price); err != nil {
		return false, err
	}
	adoptRestored(a, got)
	return true, nil
}

// postDeployCheck runs the deployed account's check (spec §16.2 step 4)
// with the phrase's keys at the generation a restore found rec at; none
// for a watch-only one, which has none of them.
func postDeployCheck(ctx context.Context, caller pq.Caller, chainID *big.Int, seed []byte, rec pqAccount, price *big.Int) error {
	if rec.State != PQDeployed {
		return nil
	}
	k, err := derivePQKeys(seed, rec.ChainID, pq.Branch(rec.Branch), rec.Index, rec.Generation)
	if err != nil {
		return err
	}
	defer k.wipe()
	return pq.PostDeployCheck(ctx, caller, util.HexToAddress(rec.Address), k.AccountKeys, chainID, crypto.PubkeyToAddress(k.Gas.PublicKey), price, time.Now())
}

// adoptRestored brings a wallet-held account that wasn't activated here up
// to date with what a restore found of it deployed (got): where, under
// which entry, its keys and generation, watch-only or to cancel anything
// pending first. Its own records (name, settings, queue) stay.
func adoptRestored(a *pqAccount, got pqAccount) {
	a.State, a.Restore, a.RestoreNonce, a.DeployedBlock = got.State, got.Restore, got.RestoreNonce, got.DeployedBlock
	a.Address, a.Factory, a.Verifier = got.Address, got.Factory, got.Verifier
	a.Generation, a.PQKey, a.ECDSASigner = got.Generation, slices.Clone(got.PQKey), got.ECDSASigner
	clearDeployment(a)
}

// valueForwardGas bounds what deployAndFund's forwarding of its value
// adds: a value call to the warm account (9,000) and its receive().
const valueForwardGas = 15_000

// activation is what deploying an account with its first funds costs.
type activation struct {
	deployCall []byte
	deployGas  uint64
	fees       *big.Int // the deployment's and the float transfer's
	float      *big.Int // F, for the gas key
	needed     *big.Int // what an activation is suggested to bring in
}

func (w *Wallet) activationCost(ctx context.Context, ec *client.Client, entry *pq.Deployment, a *pqAccount, from util.Address, price *big.Int) (*activation, error) {
	call, err := pq.PackFactory("deployAndFund", entry.Verifier, a.PQKey, util.HexToAddress(a.ECDSASigner), big.NewInt(int64(a.Generation)))
	if err != nil {
		return nil, err
	}
	// Estimated without value, which needs no balance; forwarding it to the
	// account costs at most valueForwardGas more
	gas, err := ec.EstimateGas(ctx, parallax.CallMsg{From: from, To: &entry.Factory, Data: call})
	if err != nil {
		return nil, fmt.Errorf("wallet: the activation would fail: %w", err)
	}
	gas += valueForwardGas
	gas += gas / 10
	act := &activation{deployCall: call, deployGas: gas, float: new(big.Int)}
	deployFee := new(big.Int).Mul(price, new(big.Int).SetUint64(gas))
	act.fees = new(big.Int).Set(deployFee)
	if a.Settings.FeeReserve {
		if act.float, err = pqFloat(entry, price); err != nil {
			return nil, err
		}
		act.fees.Add(act.fees, new(big.Int).Mul(price, big.NewInt(21_000)))
	}
	act.needed = new(big.Int).Mul(deployFee, big.NewInt(deployCostMultiple))
	act.needed.Add(act.needed, act.fees).Add(act.needed, act.float)
	return act, nil
}

// PQActivateResult is an activation sent (PQActivateFrom): its
// transaction, and whether the fee reserve's transfer went with it.
type PQActivateResult struct {
	Hash  string `json:"hash"`
	Nonce uint64 `json:"nonce"`
	// ReserveUnfunded: the fee reserve's transfer, after the activation's,
	// wasn't sent (its signing failed, or the node refused it). Nothing of
	// it left the paying account. The record keeps
	// it so (PQAccountView.ReserveUnfunded): with no relay service set up
	// the account can't send until its reserve is funded (PQFundReserve);
	// through a relay service, its first payment tops the reserve up
	ReserveUnfunded bool `json:"reserveUnfunded,omitempty"`
	// Unsure: kept, then cut off as it went to the node, so it may not be
	// in the pool; it's followed and sent again all the same (no error)
	Unsure bool `json:"unsure,omitempty"`
}

// activationState is why account a can't be activated, nil if it can:
// it's on its way (ErrPQDeploying), active (ErrPQAlreadyActive), or
// watch-only (ErrPQAlreadyWatch).
func activationState(a *pqAccount) error {
	switch a.State {
	case PQCreated:
		return nil
	case PQDeploying:
		return ErrPQDeploying
	case PQWatch:
		return ErrPQAlreadyWatch
	}
	return ErrPQAlreadyActive
}

// activationEntry is account a's deployment-list entry for its activation:
// ErrPQDeprecated once retired, as nothing is deployed with what a retired
// entry lists.
func (w *Wallet) activationEntry(a *pqAccount) (pq.Deployment, error) {
	entry, err := w.pqEntry(a)
	if err != nil {
		return pq.Deployment{}, err
	}
	if entry.Deprecated != pq.DeprecatedNone {
		return pq.Deployment{}, ErrPQDeprecated
	}
	return entry, nil
}

// storedKeysMatch checks that the keys the phrase gives now (k) are those
// account a was stored with, and make its address under entry: what's
// deployed and funded is what the phrase controls (spec §5.4). A fault at
// its creation, or now, is refused (ErrPQKeyMismatch) before anything is
// sent. Keys or an address that differ may be this computer's fault, as a
// signing's would be: it latches (pq.ReportFault), nothing signs until
// the wallet restarts, and the error wraps pq.ErrSigningFault too, which
// it is said as. Another factory or verifier is the record's or the
// list's, and doesn't.
func storedKeysMatch(entry *pq.Deployment, a *pqAccount, k *pqKeys) error {
	addr, err := entry.Predict(k.PQKey(), k.LegAddress(), big.NewInt(int64(a.Generation)))
	if err != nil {
		return err
	}
	if !strings.EqualFold(entry.Factory.Hex(), a.Factory) || !strings.EqualFold(entry.Verifier.Hex(), a.Verifier) {
		return ErrPQKeyMismatch
	}
	if !bytes.Equal(k.PQKey(), a.PQKey) || !strings.EqualFold(k.LegAddress().Hex(), a.ECDSASigner) ||
		!strings.EqualFold(crypto.PubkeyToAddress(k.Gas.PublicKey).Hex(), a.GasKey) || !strings.EqualFold(addr.Hex(), a.Address) {
		logging.Error("A quantum-safe account's keys don't give its record: signing is off until restart", "index", a.Index)
		// Said as the fault it may be (pq.err.signingFault): signing is
		// off, and removing the account wouldn't help
		return fmt.Errorf("%w: %w", ErrPQKeyMismatch, pq.ReportFault())
	}
	return nil
}

// PQActivateFrom activates an account by a payment from another of the
// wallet's accounts, the one way version 1 activates (spec §16.3): a
// deployAndFund of amountWei, at least 0.01 LAX, and the gas key's float,
// after the dry run (a failure of which is ErrPQActivationCheck). Both are
// signed, then kept in the record, then sent.
// maxTotalWei is the total the user reviewed (PQActivationQuote's
// totalWei: the amount, the fees and the float), "" for no bound: an
// activation that would take more from the paying account is refused
// (ErrPQPriceChanged) before anything is signed. It runs under
// w.pq.opMu, on a copy of the account, which it writes back (pqCommit)
// once both are signed, before either is sent; and back as it was should
// the node refuse the activation.
func (w *Wallet) PQActivateFrom(id, from, amountWei, maxTotalWei, password string) (PQActivateResult, error) {
	if err := w.requireOpen(); err != nil {
		return PQActivateResult{}, err
	}
	amount, err := parseWei(amountWei, ErrBadAmount)
	if err != nil {
		return PQActivateResult{}, err
	}
	if amount.Cmp(minActivation) < 0 {
		return PQActivateResult{}, ErrPQActivation
	}
	var bound *big.Int
	if maxTotalWei != "" {
		if bound, err = parseWei(maxTotalWei, ErrBadAmount); err != nil {
			return PQActivateResult{}, err
		}
	}
	acc, err := w.find(from)
	if err != nil {
		return PQActivateResult{}, err
	}
	// One operation on the accounts at a time: the engine's pass, which
	// follows an activation, never sees this one half made. Taken first,
	// so waiting for a pass takes nothing from its time, and the price is
	// the one it finds then
	w.pq.opMu.Lock()
	defer w.pq.opMu.Unlock()
	ec, caller, chainID, done, err := w.pqNode()
	if err != nil {
		return PQActivateResult{}, err
	}
	defer done()
	ctx, cancel, err := w.pqContext(3 * time.Minute)
	if err != nil {
		return PQActivateResult{}, err
	}
	defer cancel()
	price, err := w.pqPrice(ctx, ec)
	if err != nil {
		return PQActivateResult{}, err
	}

	cur, err := w.pqAccountByID(id)
	if err != nil {
		return PQActivateResult{}, err
	}
	before := cloneAccount(cur)
	a := cloneAccount(cur)
	if err := activationState(&a); err != nil {
		return PQActivateResult{}, err
	}
	entry, err := w.activationEntry(&a)
	if err != nil {
		return PQActivateResult{}, err
	}
	// What it lists is on chain: no value goes to an account whose code
	// isn't the audited one
	if err := entry.CheckCode(func(x util.Address) ([]byte, error) { return ec.CodeAt(ctx, x, nil) }); err != nil {
		return PQActivateResult{}, err
	}
	// Deployed already, by the phrase elsewhere or by whoever ran what a
	// dry run showed its node: its nonce has moved past the dry run's
	// intents, which would fail it every time. Brought up to date as a
	// restore would, with nothing sent
	var deployed bool
	err = w.withSeed(a.SeedID, password, func(seed []byte) error {
		deployed, err = w.adoptIfDeployed(ctx, ec, caller, chainID, entry, seed, &a, price)
		return err
	})
	if err != nil {
		return PQActivateResult{}, err
	}
	if deployed {
		if err := w.pqCommit(id, before, a); err != nil {
			return PQActivateResult{}, err
		}
		logging.Info("A quantum-safe account to activate is deployed already", "index", a.Index, "state", a.State)
		if a.State == PQWatch {
			return PQActivateResult{}, ErrPQAlreadyWatch
		}
		return PQActivateResult{}, ErrPQAlreadyActive
	}
	cost, err := w.activationCost(ctx, ec, &entry, &a, acc.Address, price)
	if err != nil {
		return PQActivateResult{}, err
	}
	need := new(big.Int).Add(amount, cost.fees)
	need.Add(need, cost.float)
	// Dearer than reviewed (the price rose, the reserve's float with it):
	// reviewed again before anything is signed
	if bound != nil && need.Cmp(bound) > 0 {
		return PQActivateResult{}, ErrPQPriceChanged
	}
	// The keys the phrase gives now must be those stored, which the
	// deployment is made with; then the dry run, with them
	var gasAddr util.Address
	err = w.withSeed(a.SeedID, password, func(seed []byte) error {
		k, err := derivePQKeys(seed, a.ChainID, pq.Branch(a.Branch), a.Index, a.Generation)
		if err != nil {
			return err
		}
		defer k.wipe()
		if err := storedKeysMatch(&entry, &a, k); err != nil {
			return err
		}
		gasAddr = crypto.PubkeyToAddress(k.Gas.PublicKey)
		err = activationDryRun(ctx, caller, &entry, k.AccountKeys, chainID, big.NewInt(int64(a.Generation)), gasAddr, price, time.Now())
		if errors.Is(err, pq.ErrDryRun) || errors.Is(err, pq.ErrLiveness) {
			// Said as an activation's, which created nothing and sent nothing
			err = fmt.Errorf("%w: %w", ErrPQActivationCheck, err)
		}
		return err
	})
	if err != nil {
		return PQActivateResult{}, err
	}
	bal, err := ec.PendingBalanceAt(ctx, acc.Address)
	if err != nil {
		return PQActivateResult{}, err
	}
	if bal.Cmp(need) < 0 {
		return PQActivateResult{}, ErrInsufficientFee
	}
	if err := stillOn(ctx); err != nil {
		return PQActivateResult{}, err
	}

	// Signed under keyMu at the paying account's next nonces; kept in the
	// record before anything goes out, so that a lock, a crash or a full
	// disk after it can't lose what's sent (it's followed, and sent again,
	// from the record), and a retry can't pay a second activation
	// Read before keyMu, which the store's lock comes before
	all, err := w.pqAccounts()
	if err != nil {
		return PQActivateResult{}, err
	}
	var deploy, float *types.Transaction
	err = w.underKeyMu(func() error {
		nonce, err := ec.PendingNonceAt(ctx, acc.Address)
		if err != nil {
			return err
		}
		// Neither may take the nonce of what's kept to be sent again, nor
		// fill a gap that one given up on waits behind (gapHolds)
		if keptAt(all, acc.Address, nonce) || a.Settings.FeeReserve && keptAt(all, acc.Address, nonce+1) {
			return ErrPQPayerWaiting
		}
		if w.gapHeldFrom(acc.Address) {
			return ErrPQPayerHeld
		}
		if deploy, err = w.sign(acc, password, types.NewTransaction(nonce, entry.Factory, amount, cost.deployGas, price, cost.deployCall), chainID); err != nil {
			return err
		}
		if a.Settings.FeeReserve {
			// Not signed, the activation goes alone, its reserve
			// unfunded
			if float, err = w.sign(acc, password, types.NewTransaction(nonce+1, gasAddr, cost.float, 21_000, price, nil), chainID); err != nil {
				logging.Warn("The fee reserve's transfer of a quantum-safe account's activation wasn't signed", "err", err)
				float = nil
			}
		}
		return nil
	})
	if err != nil {
		return PQActivateResult{}, err
	}
	if err := stillOn(ctx); err != nil {
		return PQActivateResult{}, err
	}
	raw, err := deploy.MarshalBinary()
	if err != nil {
		return PQActivateResult{}, err
	}
	kept := cloneAccount(a)
	kept.State, kept.DeployTx = PQDeploying, deploy.Hash().Hex()
	kept.DeployFrom, kept.DeployNonce, kept.DeployRaw = acc.Address.Hex(), deploy.Nonce(), raw
	kept.ReserveUnfunded = a.Settings.FeeReserve && float == nil
	txs := []*types.Transaction{deploy}
	if float != nil {
		if err := keepFloat(&kept, acc.Address, float); err != nil {
			return PQActivateResult{}, err
		}
		txs = append(txs, float)
	}
	if err := w.pqCommit(id, before, kept); err != nil {
		return PQActivateResult{}, fmt.Errorf("wallet: the activation couldn't be recorded, so nothing was sent: %w", err)
	}

	res := PQActivateResult{Hash: deploy.Hash().Hex(), Nonce: deploy.Nonce(), ReserveUnfunded: kept.ReserveUnfunded}
	sent, err := w.sendKept(ec, acc.Address, txs)
	switch {
	case sent == 0 && err != nil && unsureSend(err):
		// It may be in the pool: kept, it's followed and sent again
		logging.Warn("A quantum-safe account's activation may not have gone out", "err", err)
		res.Unsure = true
	case sent == 0 && err != nil:
		// Refused, with nothing out: the record goes back
		if rerr := w.pqCommit(id, kept, a); rerr != nil {
			logging.Warn("Failed to take back a refused quantum-safe account activation", "err", rerr)
		}
		return PQActivateResult{}, err
	case err != nil && !unsureSend(err):
		// The activation went; its reserve's transfer didn't
		logging.Warn("Failed to fund a quantum-safe account's fee reserve", "err", err)
		after := cloneAccount(kept)
		clearFloat(&after)
		after.ReserveUnfunded = true
		if rerr := w.pqCommit(id, kept, after); rerr != nil {
			logging.Warn("Failed to note a quantum-safe account's unfunded fee reserve", "err", rerr)
		}
		res.ReserveUnfunded = true
	}
	logging.Info("Activating a quantum-safe account from another account", "index", a.Index, "from", acc.Address)
	// Sent again while locked too, should the pool lose it
	go w.BackgroundRefresh()
	return res, nil
}

// activationDryRun is the dry run an activation runs (pq.PreDeployDryRun):
// a test has it fail.
var activationDryRun = pq.PreDeployDryRun

// ErrPQPayerRaced: another transaction of the paying account took the
// nonce an activation or a fee-reserve transfer was signed at, between its
// signing and its sending: nothing was sent.
var ErrPQPayerRaced = errors.New("wallet: another transaction from the paying account went out as this was sent, so nothing was sent: try again")

// keepFloat notes in a the fee reserve's transfer float from the plain
// account from, to follow and send again (followFloat).
func keepFloat(a *pqAccount, from util.Address, float *types.Transaction) error {
	raw, err := float.MarshalBinary()
	if err != nil {
		return err
	}
	a.FloatTx, a.FloatFrom, a.FloatNonce, a.FloatRaw = float.Hash().Hex(), from.Hex(), float.Nonce(), raw
	return nil
}

// sendKept sends txs of the plain account from, signed at its next nonces
// in order and kept already, under keyMu as every plain send is. Nothing
// goes if another transaction took the first one's nonce meanwhile
// (ErrPQPayerRaced), unless it's the first itself (the background signer
// may have sent what's kept). It reports how many went out, and what
// stopped the rest. Its time is its own, not the operation's: what's kept
// goes out though the wallet locks.
func (w *Wallet) sendKept(ec *client.Client, from util.Address, txs []*types.Transaction) (int, error) {
	if pqBeforeKeptSend != nil {
		pqBeforeKeptSend()
	}
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	ctx, cancel := keptSendContext()
	defer cancel()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	next, err := ec.PendingNonceAt(ctx, from)
	if err != nil {
		return 0, err
	}
	for i, tx := range txs {
		if tx.Nonce() < next {
			// Its nonce is taken: by it, sent already, or by another
			if _, _, err := ec.TransactionByHash(ctx, tx.Hash()); err == nil {
				continue
			}
			return i, ErrPQPayerRaced
		}
		if err := ec.SendTransaction(ctx, tx); err != nil {
			return i, fmt.Errorf("wallet: the node refused the transaction: %w", err)
		}
	}
	return len(txs), nil
}

// pqBeforeKeptSend, when set, runs as sendKept starts, its transactions
// kept and not yet sent: the tests' way to look at the record then, or to
// have another transaction take their nonce. Nil outside tests.
var pqBeforeKeptSend func()

// keptSendTimeout is sendKept's own time.
const keptSendTimeout = 30 * time.Second

// keptSendContext is sendKept's context, keptSendTimeout long: the tests
// replace it to cut a send off.
var keptSendContext = func() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), keptSendTimeout)
}

// unsureSend reports whether a send's error leaves it unknown whether the
// node took the transaction: its time ran out.
func unsureSend(err error) bool {
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// noteActivationReplaced follows a replacement (Replace) of the paying
// account from's transaction at nonce when it's an activation's or its fee
// reserve's transfer: a speed-up is what's followed and sent again from
// then on; after a cancel nothing is sent again, and the account waits for
// its activation again once the cancel is final (followDeployment), or its
// reserve counts as unfunded (followFloat). The background signer is told
// at once, the wallet locked or not (noteDeployReplaced); a replacement it
// couldn't record, as the wallet locked, is recorded once it's unlocked
// (applyReplaced), should the app still run then. A cancel is recorded
// before it's sent too (noteCancelAhead), which a quit can't lose. The
// caller holds no lock.
func (w *Wallet) noteActivationReplaced(from util.Address, nonce uint64, kind string, signed *types.Transaction) {
	if !w.opened() {
		w.replacedLater(from, nonce, kind, signed)
		return
	}
	err := w.recordReplaced(from, nonce, kind, signed)
	switch {
	case err == nil:
	case errors.Is(err, ErrLocked):
		w.replacedLater(from, nonce, kind, signed)
	default:
		logging.Warn("Failed to note a replaced quantum-safe account activation", "err", err)
		// Unrecorded: the background signer sends no activation of that
		// nonce again, rather than one the user may have cancelled
		w.noteDeployReplaced(from, nonce, nil)
	}
}

// noteCancelAhead records, before a cancel (Replace) of the paying account
// from's transaction at nonce is signed, that an activation or fee-reserve
// transfer kept at that nonce isn't to be sent again: the record keeps it
// though the wallet locks and the app quits before the cancel is noted
// after it's sent, which would otherwise live only in memory
// (replacedLater). ErrLocked while locked: then nothing is sent, as with
// the cancel's own mark (markCancel). What it took off the record comes
// back with it, for undoCancelAhead should the cancel be refused before
// anything went out (R50). Should the cancel not go out after all in a way
// that leaves it unsure, the activation or transfer is followed as one
// cancelled: it may still run, and is not sent again. The caller holds no
// lock.
func (w *Wallet) noteCancelAhead(from util.Address, nonce uint64) (*cancelAhead, error) {
	if !w.opened() {
		return nil, ErrLocked
	}
	kept, err := w.recordReplacedKept(from, nonce, ReplaceCancel, nil)
	if err != nil {
		return nil, err
	}
	return &cancelAhead{from: from, nonce: nonce, kept: kept}, nil
}

// cancelAhead is what noteCancelAhead took off the record: the kept
// activations and fee-reserve transfers it stopped sending again, from
// the paying account from at nonce.
type cancelAhead struct {
	from  util.Address
	nonce uint64
	kept  []keptRaw
}

// keptRaw is a kept transaction a cancel stopped sending again: account
// id's activation, or its fee-reserve transfer (float), tx by hash.
type keptRaw struct {
	id, tx string
	float  bool
	raw    []byte
	// resend: the background signer may send it again; not a fee-reserve
	// transfer to a gas key set aside or no longer used (as followFloat)
	resend bool
}

// undoCancelAhead puts back what noteCancelAhead took off the record, the
// cancel refused before anything went out (a wrong password, a fee or
// balance short, the device or the node refusing it): the activation or
// transfer is sent again as before, by the engine and the background
// signer. Only where the record still follows that transaction with
// nothing kept to send, and the node's pool still holds it: no other
// replacement (a cancel made meanwhile) took its place. Should the wallet
// have locked meanwhile (the device's prompt open as the auto-lock came),
// it's put back once it's unlocked (applyReplaced), with the same checks
// then, and the background signer sends it again meanwhile (R74). Should
// the store be unwritable, the one cancelled stays followed as cancelled
// (it may still run, and isn't sent again). The caller holds no lock.
func (w *Wallet) undoCancelAhead(ahead *cancelAhead) {
	if ahead == nil || len(ahead.kept) == 0 || w.node == nil {
		return
	}
	// Read once: the node may stop between two reads (R75)
	prl := w.node.Parallax()
	if prl == nil {
		return
	}
	pool := prl.TxPool()
	err := w.updatePQ(func(s *pqStoreFile) error {
		for _, k := range ahead.kept {
			a, err := findPQ(s, k.id)
			if err != nil || !pool.Has(util.HexToHash(k.tx)) {
				continue
			}
			switch {
			case k.float && a.FloatTx == k.tx && len(a.FloatRaw) == 0:
				a.FloatRaw = slices.Clone(k.raw)
			case !k.float && a.State == PQDeploying && a.DeployTx == k.tx && len(a.DeployRaw) == 0:
				a.DeployRaw = slices.Clone(k.raw)
			}
		}
		return nil
	})
	if errors.Is(err, ErrLocked) {
		// Locked: kept to be put back as it unlocks, sent again by the
		// background signer until then while the pool still holds it
		for _, k := range ahead.kept {
			if k.resend && pool.Has(util.HexToHash(k.tx)) {
				w.noteDeployReplaced(ahead.from, ahead.nonce, k.raw)
			}
		}
		w.bg.mu.Lock()
		w.bg.undoLater = append(w.bg.undoLater, ahead)
		w.bg.mu.Unlock()
		return
	}
	if err != nil {
		logging.Warn("Failed to take back a cancel of a quantum-safe account activation that didn't go out: it's followed as cancelled", "err", err)
		return
	}
	if err := w.refreshBackground(); err != nil && !errors.Is(err, ErrLocked) {
		logging.Warn("Failed to update the quantum-safe background signer", "err", err)
	}
}

// recordReplaced is noteActivationReplaced's record of a replacement, and
// the background signer told of it once recorded. signed is nil for a
// cancel recorded before it's signed (noteCancelAhead). Nothing kept at
// that nonce is no error.
func (w *Wallet) recordReplaced(from util.Address, nonce uint64, kind string, signed *types.Transaction) error {
	_, err := w.recordReplacedKept(from, nonce, kind, signed)
	return err
}

// recordReplacedKept is recordReplaced, which also says what a cancel
// stopped sending again.
func (w *Wallet) recordReplacedKept(from util.Address, nonce uint64, kind string, signed *types.Transaction) ([]keptRaw, error) {
	var raw []byte
	if kind == ReplaceSpeedUp {
		var err error
		if raw, err = signed.MarshalBinary(); err != nil {
			return nil, err
		}
	}
	errNone := errors.New("no activation")
	var bgRaw []byte // what the background signer sends again from now on
	var kept []keptRaw
	err := w.updatePQ(func(s *pqStoreFile) error {
		changed := false
		kept = nil
		for i := range s.Accounts {
			a := &s.Accounts[i]
			if a.State == PQDeploying && strings.EqualFold(a.DeployFrom, from.Hex()) && a.DeployNonce == nonce {
				switch kind {
				case ReplaceSpeedUp:
					a.DeployTx, a.DeployRaw = signed.Hash().Hex(), raw
					bgRaw = raw
				case ReplaceCancel:
					if len(a.DeployRaw) > 0 {
						kept = append(kept, keptRaw{id: pqID(*a), tx: a.DeployTx, raw: slices.Clone(a.DeployRaw), resend: true})
					}
					a.DeployRaw = nil
				}
				changed = true
			}
			if a.FloatTx != "" && strings.EqualFold(a.FloatFrom, from.Hex()) && a.FloatNonce == nonce {
				switch kind {
				case ReplaceSpeedUp:
					a.FloatTx, a.FloatRaw = signed.Hash().Hex(), raw
					bgRaw = raw
				case ReplaceCancel:
					if len(a.FloatRaw) > 0 {
						kept = append(kept, keptRaw{id: pqID(*a), tx: a.FloatTx, float: true, raw: slices.Clone(a.FloatRaw), resend: !a.Drained && a.Settings.FeeReserve})
					}
					a.FloatRaw = nil
				}
				changed = true
			}
		}
		if !changed {
			return errNone
		}
		return nil
	})
	switch {
	case errors.Is(err, errNone):
		return nil, nil
	case err != nil:
		return nil, err
	}
	w.noteDeployReplaced(from, nonce, bgRaw)
	return kept, nil
}

// PQFundReserveQuote is what funding an account's fee reserve by a plain
// transfer from another of the wallet's accounts costs (PQFundReserve),
// for its review: the reserve topped up to its float F (spec §12.1).
type PQFundReserveQuote struct {
	From       string `json:"from"`
	GasKey     string `json:"gasKey"`     // the reserve's address, which it pays
	ReserveWei string `json:"reserveWei"` // what the reserve holds, what's on its way included
	ValueWei   string `json:"valueWei"`   // what goes to it: F less what it holds
	FeeWei     string `json:"feeWei"`     // the transfer's network fee
	TotalWei   string `json:"totalWei"`   // value + fee
	BalanceWei string `json:"balanceWei"`
	Sufficient bool   `json:"sufficient"`
}

// Funding a fee reserve: refused while the reserve is set aside
// (ErrPQReserveDrained), and when it holds its float already, or will once
// what's on its way arrives, or while a transfer of the wallet's to it is
// followed, or given up on behind a gap and still in the node's pool
// (ErrPQReserveFull).
var (
	ErrPQReserveDrained = errors.New("wallet: this account's fee reserve is set aside: trust it again before funding it")
	ErrPQReserveFull    = errors.New("wallet: this account's fee reserve holds enough already, or its funding is on its way")
)

// ErrPQPayerWaiting: an activation or fee-reserve transfer the wallet
// keeps, from the paying account, waits to be sent again at the nonce a
// new one would take (keptAt): nothing was signed. The engine sends a
// kept one again at its next pass, or gives it up after keptGapBlocks
// behind a gap (then ErrPQPayerHeld while the node's pool holds it).
var ErrPQPayerWaiting = errors.New("wallet: an earlier activation or fee-reserve transfer from this account waits to be sent again, so nothing was sent: try again later, or pay from another account")

// ErrPQPayerHeld: an activation or fee-reserve transfer from the paying
// account, given up on behind a gap in its nonces (an earlier transaction
// of its gone from this computer's node), is still in that node's pool,
// where a new transaction from that account would fill the gap and let it
// run: nothing was signed (gapHolds, R70). It isn't sent again; it runs
// should the earlier transaction come back, and is dropped from the pool
// otherwise, at the latest when the app restarts. Paying from another
// account isn't offered: should the held one run all the same, the
// account would be activated, or its reserve funded, twice.
var ErrPQPayerHeld = errors.New("wallet: an earlier activation or fee-reserve transfer from this account still waits in this computer's node behind a transaction of the account's that's gone, and a new one would let it run, so nothing was sent: it runs should that transaction come back, and is dropped otherwise, at the latest when the app restarts")

// keptAt reports whether one of accounts' kept activations or fee-reserve
// transfers, which the engine sends again while their nonce is unused
// (deploymentMissing, followFloat), is the paying account from's at
// nonce: a new transaction there would take its place, and leave it, or
// the account it activates, waiting on a nonce that's gone.
func keptAt(accounts []pqAccount, from util.Address, nonce uint64) bool {
	return slices.ContainsFunc(accounts, func(a pqAccount) bool {
		return a.State == PQDeploying && len(a.DeployRaw) > 0 && strings.EqualFold(a.DeployFrom, from.Hex()) && a.DeployNonce == nonce ||
			a.FloatTx != "" && len(a.FloatRaw) > 0 && strings.EqualFold(a.FloatFrom, from.Hex()) && a.FloatNonce == nonce
	})
}

// floatComing reports whether a fee-reserve transfer of the wallet's to
// a's gas key is followed (followFloat) until it's final: kept, to be sent
// again should the pool lose it, or cancelled (Replace), which the
// transfer may still win until the cancel is in a block that's final.
// Either may fund the reserve, so a second transfer isn't signed meanwhile
// (R52): the record follows one transfer only.
func floatComing(a *pqAccount) bool {
	return a.FloatTx != ""
}

// floatCancelled reports whether the fee-reserve transfer followed
// (floatComing) was cancelled: nothing is kept to send it again.
func floatCancelled(a *pqAccount) bool {
	return a.FloatTx != "" && len(a.FloatRaw) == 0
}

// fundReserve prices topping account a's fee reserve up to its float from
// the plain account from: the transfer's value and fee, at the policy
// price, and what the reserve holds with what's on its way.
func (w *Wallet) fundReserve(ctx context.Context, ec *client.Client, a *pqAccount, from util.Address, price *big.Int) (value, fee, held *big.Int, err error) {
	switch {
	case a.State == PQCreated:
		return nil, nil, nil, ErrPQNotDeployed
	case a.State == PQWatch:
		return nil, nil, nil, ErrPQAlreadyWatch
	case a.Drained || !a.Settings.FeeReserve:
		return nil, nil, nil, ErrPQReserveDrained
	case floatComing(a):
		// One followed already, which a second would make the record
		// forget: it may be out of the pool, and still come
		return nil, nil, nil, ErrPQReserveFull
	case w.gapHeldFloat(pqID(*a)):
		// One given up on behind a gap still in this node's pool: whatever
		// fills the gap runs it, and a second from any account would fund
		// the reserve twice (R71)
		return nil, nil, nil, ErrPQReserveFull
	}
	entry, err := w.pqEntry(a)
	if err != nil {
		return nil, nil, nil, err
	}
	f, err := pqFloat(&entry, price)
	if err != nil {
		return nil, nil, nil, err
	}
	if held, err = ec.PendingBalanceAt(ctx, util.HexToAddress(a.GasKey)); err != nil {
		return nil, nil, nil, err
	}
	if held.Cmp(f) >= 0 {
		return nil, nil, held, ErrPQReserveFull
	}
	value = new(big.Int).Sub(f, held)
	fee = new(big.Int).Mul(price, big.NewInt(21_000))
	return value, fee, held, nil
}

// PQFundReserveQuote prices funding account id's fee reserve from the
// wallet's account from (PQFundReserve), without signing anything.
func (w *Wallet) PQFundReserveQuote(id, from string) (PQFundReserveQuote, error) {
	if err := w.requireOpen(); err != nil {
		return PQFundReserveQuote{}, err
	}
	acc, err := w.find(from)
	if err != nil {
		return PQFundReserveQuote{}, err
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return PQFundReserveQuote{}, err
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	price, err := w.pqPrice(ctx, ec)
	if err != nil {
		return PQFundReserveQuote{}, err
	}
	a, err := w.pqAccountByID(id)
	if err != nil {
		return PQFundReserveQuote{}, err
	}
	value, fee, held, err := w.fundReserve(ctx, ec, &a, acc.Address, price)
	if err != nil {
		return PQFundReserveQuote{}, err
	}
	bal, err := ec.PendingBalanceAt(ctx, acc.Address)
	if err != nil {
		return PQFundReserveQuote{}, err
	}
	total := new(big.Int).Add(value, fee)
	return PQFundReserveQuote{
		From: acc.Address.Hex(), GasKey: a.GasKey, ReserveWei: held.String(), ValueWei: value.String(),
		FeeWei: fee.String(), TotalWei: total.String(), BalanceWei: bal.String(), Sufficient: bal.Cmp(total) >= 0,
	}, nil
}

// PQFundReserve funds account id's fee reserve (its gas key) by a plain
// transfer from the wallet's account from, topping it up to its float F:
// for an account whose reserve wasn't funded with its activation, or ran
// dry, which with no relay service set up can't send at all (pq.err.
// feeReserve). maxTotalWei is the total the user reviewed
// (PQFundReserveQuote's totalWei), "" for no bound: a dearer transfer is
// refused (ErrPQPriceChanged) before anything is signed. The transfer is
// kept in the record before it goes out, and followed and sent again as an
// activation is (followFloat). It runs under w.pq.opMu.
func (w *Wallet) PQFundReserve(id, from, maxTotalWei, password string) (SentTx, error) {
	if err := w.requireOpen(); err != nil {
		return SentTx{}, err
	}
	var bound *big.Int
	if maxTotalWei != "" {
		var err error
		if bound, err = parseWei(maxTotalWei, ErrBadAmount); err != nil {
			return SentTx{}, err
		}
	}
	acc, err := w.find(from)
	if err != nil {
		return SentTx{}, err
	}
	w.pq.opMu.Lock()
	defer w.pq.opMu.Unlock()
	ec, _, chainID, done, err := w.pqNode()
	if err != nil {
		return SentTx{}, err
	}
	defer done()
	ctx, cancel, err := w.pqContext(time.Minute)
	if err != nil {
		return SentTx{}, err
	}
	defer cancel()
	price, err := w.pqPrice(ctx, ec)
	if err != nil {
		return SentTx{}, err
	}
	cur, err := w.pqAccountByID(id)
	if err != nil {
		return SentTx{}, err
	}
	a := cloneAccount(cur)
	value, fee, _, err := w.fundReserve(ctx, ec, &a, acc.Address, price)
	if err != nil {
		return SentTx{}, err
	}
	total := new(big.Int).Add(value, fee)
	if bound != nil && total.Cmp(bound) > 0 {
		return SentTx{}, ErrPQPriceChanged
	}
	bal, err := ec.PendingBalanceAt(ctx, acc.Address)
	if err != nil {
		return SentTx{}, err
	}
	if bal.Cmp(total) < 0 {
		return SentTx{}, ErrInsufficientFee
	}
	// Read before keyMu, which the store's lock comes before
	all, err := w.pqAccounts()
	if err != nil {
		return SentTx{}, err
	}
	var float *types.Transaction
	err = w.underKeyMu(func() error {
		nonce, err := ec.PendingNonceAt(ctx, acc.Address)
		if err != nil {
			return err
		}
		if keptAt(all, acc.Address, nonce) {
			return ErrPQPayerWaiting
		}
		if w.gapHeldFrom(acc.Address) {
			return ErrPQPayerHeld
		}
		float, err = w.sign(acc, password, types.NewTransaction(nonce, util.HexToAddress(a.GasKey), value, 21_000, price, nil), chainID)
		return err
	})
	if err != nil {
		return SentTx{}, err
	}
	if err := stillOn(ctx); err != nil {
		return SentTx{}, err
	}
	kept := cloneAccount(a)
	if err := keepFloat(&kept, acc.Address, float); err != nil {
		return SentTx{}, err
	}
	if err := w.pqCommit(id, a, kept); err != nil {
		return SentTx{}, fmt.Errorf("wallet: the transfer couldn't be recorded, so nothing was sent: %w", err)
	}
	res := SentTx{Hash: float.Hash().Hex(), Nonce: float.Nonce()}
	if _, err := w.sendKept(ec, acc.Address, []*types.Transaction{float}); err != nil {
		if !unsureSend(err) {
			if rerr := w.pqCommit(id, kept, a); rerr != nil {
				logging.Warn("Failed to take back a refused fee-reserve transfer", "err", rerr)
			}
			return SentTx{}, err
		}
		res.Hash, res.Unsure = "", true
	}
	logging.Info("Funding a quantum-safe account's fee reserve", "index", a.Index, "from", acc.Address)
	go w.BackgroundRefresh()
	return res, nil
}

// PQActivationQuote is what activating an account by a payment from
// another of the wallet's accounts costs (PQActivateFrom), for its review.
type PQActivationQuote struct {
	From     string `json:"from"`
	ValueWei string `json:"valueWei"`
	// FeeWei is the network's: the deployment's, and the fee-reserve
	// transfer's when the account keeps one
	FeeWei string `json:"feeWei"`
	// ReserveWei goes to the account's fee reserve: it stays the user's
	ReserveWei  string `json:"reserveWei"`
	TotalWei    string `json:"totalWei"` // value + fee + reserve
	BalanceWei  string `json:"balanceWei"`
	MaxValueWei string `json:"maxValueWei"` // the most the payment can carry, "0" when not even the least
	MinValueWei string `json:"minValueWei"` // the least it must carry (0.01 LAX)
	Sufficient  bool   `json:"sufficient"`  // the balance covers the total, and the value is at least the least
}

// PQActivationQuote prices activating account id by a payment of
// amountWei from the wallet's account from, without signing anything.
func (w *Wallet) PQActivationQuote(id, from, amountWei string) (PQActivationQuote, error) {
	if err := w.requireOpen(); err != nil {
		return PQActivationQuote{}, err
	}
	amount, err := parseWei(amountWei, ErrBadAmount)
	if err != nil {
		return PQActivationQuote{}, err
	}
	acc, err := w.find(from)
	if err != nil {
		return PQActivationQuote{}, err
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return PQActivationQuote{}, err
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	price, err := w.pqPrice(ctx, ec)
	if err != nil {
		return PQActivationQuote{}, err
	}
	// A copy: the store's lock isn't held across the node
	acct, err := w.pqAccountByID(id)
	if err != nil {
		return PQActivationQuote{}, err
	}
	if err := activationState(&acct); err != nil {
		return PQActivationQuote{}, err
	}
	entry, err := w.activationEntry(&acct)
	if err != nil {
		return PQActivationQuote{}, err
	}
	cost, err := w.activationCost(ctx, ec, &entry, &acct, acc.Address, price)
	if err != nil {
		return PQActivationQuote{}, err
	}
	bal, err := ec.PendingBalanceAt(ctx, acc.Address)
	if err != nil {
		return PQActivationQuote{}, err
	}
	total := new(big.Int).Add(amount, cost.fees)
	total.Add(total, cost.float)
	most := new(big.Int).Sub(bal, cost.fees)
	most.Sub(most, cost.float)
	if most.Cmp(minActivation) < 0 {
		most.SetInt64(0)
	}
	return PQActivationQuote{
		From:        acc.Address.Hex(),
		ValueWei:    amount.String(),
		FeeWei:      cost.fees.String(),
		ReserveWei:  cost.float.String(),
		TotalWei:    total.String(),
		BalanceWei:  bal.String(),
		MaxValueWei: most.String(),
		MinValueWei: minActivation.String(),
		Sufficient:  bal.Cmp(total) >= 0 && amount.Cmp(minActivation) >= 0,
	}, nil
}

// PQActivationNeeded is what activating an account is suggested to
// bring in: five times its deployment's cost and the fees, 0.01 LAX at
// least. The activation flow starts at it.
func (w *Wallet) PQActivationNeeded(id string) (string, error) {
	if err := w.requireOpen(); err != nil {
		return "", err
	}
	ec, _, _, done, err := w.pqNode()
	if err != nil {
		return "", err
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	price, err := w.pqPrice(ctx, ec)
	if err != nil {
		return "", err
	}
	// A copy: the store's lock isn't held across the node
	a, err := w.pqAccountByID(id)
	if err != nil {
		return "", err
	}
	entry, err := w.activationEntry(&a)
	if err != nil {
		return "", err
	}
	// Estimated from the factory itself: no payer need hold anything yet
	cost, err := w.activationCost(ctx, ec, &entry, &a, entry.Factory, price)
	if err != nil {
		return "", err
	}
	if cost.needed.Cmp(minActivation) < 0 {
		return minActivation.String(), nil
	}
	return cost.needed.String(), nil
}
