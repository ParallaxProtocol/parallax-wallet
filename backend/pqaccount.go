// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"strings"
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
// (PQ-ACCOUNT-SPEC.md §6.1, §7.3, §9; implementation plan §4.3, §4.5, M3).
//
// An account is made by keys from its owner phrase, checked against the
// deployed verifier and dry-run through the real factory before anything
// is stored. It isn't deployed then: it is deployed by a payment from
// another of the user's accounts (§9.2), and receives only once that
// deployment is final.
//
// Lock order: w.pq.mu → w.keyMu → w.mu → the session. Keys are derived
// under keyMu; the node's checks and sends run with only w.pq.mu held.

var (
	ErrPQNoDeployment = errors.New("wallet: quantum-safe accounts aren't available on this network yet")
	ErrPQAccountGap   = errors.New("wallet: the last 20 quantum-safe accounts of this recovery phrase are unused: use one of them first")
	ErrPQNotDeployed  = errors.New("wallet: the quantum-safe account isn't activated yet")
	ErrPQActivation   = errors.New("wallet: an activation pays at least 0.01 LAX")
	ErrPQCreateRaced  = errors.New("wallet: that account was added while this one was checked: try again")
	// ErrPQAlreadyActive: an activation found the account deployed already
	// (adoptDeployed), and brought its record up to date instead
	ErrPQAlreadyActive = errors.New("wallet: the quantum-safe account is active on the chain already")
)

// How many unused accounts may come in a row: restore's gap (spec §6.2,
// §6.3).
const pqGap = 20

// deployCostMultiple is how many times its deployment's cost an
// activation is suggested to bring in (spec §9.2's first-funds threshold).
const deployCostMultiple = 5

// minActivation is the least a payment from another account activates an
// account with.
var minActivation = new(big.Int).Div(new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil), big.NewInt(100)) // 0.01 LAX

// SetPQDeployments replaces the deployment list the wallet ships, for
// development chains and private devnets, and for tests. nil restores it.
func (w *Wallet) SetPQDeployments(l *pq.DeploymentList) { w.pqList.Store(l) }

func (w *Wallet) pqDeployments() (*pq.DeploymentList, error) {
	if l := w.pqList.Load(); l != nil {
		return l, nil
	}
	// The development chain's genesis has the contracts (devchain.go)
	if w.node != nil && w.node.OnDevChain() {
		return pq.DevDeployments(devNetworkID)
	}
	return pq.Deployments()
}

// pqDeploymentList is the list the wallet uses, settable (pqaccount.go).
type pqDeploymentList = atomic.Pointer[pq.DeploymentList]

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

// withSeed runs f with an account's owner phrase's seed, derived under
// w.keyMu and destroyed afterwards. f runs without keyMu.
func (w *Wallet) withSeed(seedID, password string, f func(seed []byte) error) error {
	w.keyMu.Lock()
	buf, err := w.ownerSeed(seedID, password)
	w.keyMu.Unlock()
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
// account passes its checks (PQCreate).
func (w *Wallet) PQNewWords() ([]string, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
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
// nothing is kept (implementation plan §4.3: "nothing was created").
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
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
	var mine []pqAccount
	for _, a := range store.Accounts {
		if a.SeedID == req.SeedID && req.SeedID != "" && a.ChainID == chainID.Uint64() && a.Branch == uint8(pq.Own) {
			mine = append(mine, a)
		}
	}
	if req.SeedID != "" {
		mine = append(mine, removedFor(&store, req.SeedID, chainID.Uint64(), uint8(pq.Own))...)
	}
	slices.SortFunc(mine, func(a, b pqAccount) int { return int(a.Index) - int(b.Index) })
	index := uint32(0)
	if len(mine) > 0 {
		index = mine[len(mine)-1].Index + 1
	}
	if len(mine) >= pqGap && !slices.ContainsFunc(mine[len(mine)-pqGap:], pqUsed) {
		return PQAccountView{}, ErrPQAccountGap
	}

	// The seed: a new phrase's from its words, or a stored one's
	var seed *memguard.LockedBuffer
	if req.Words != "" {
		words := strings.Join(strings.Fields(req.Words), " ")
		if len(strings.Fields(words)) != ownerSeedWords {
			return PQAccountView{}, ErrOwnerSeedLength
		}
		pass, err := normPassphrase(req.Passphrase)
		if err != nil {
			return PQAccountView{}, err
		}
		raw, err := bip39.NewSeedWithErrorChecking(words, pass)
		if err != nil {
			return PQAccountView{}, ErrBadMnemonic
		}
		seed = memguard.NewBufferFromBytes(raw)
	} else {
		w.keyMu.Lock()
		seed, err = w.ownerSeed(req.SeedID, password)
		w.keyMu.Unlock()
		if err != nil {
			return PQAccountView{}, err
		}
	}
	defer seed.Destroy()

	keys, err := derivePQKeys(seed.Bytes(), chainID.Uint64(), pq.Own, index, 0)
	if err != nil {
		return PQAccountView{}, err
	}
	defer keys.wipe()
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
	account, err := entry.Predict(keys.SLH.Public(), keys.LegAddress(), big.NewInt(0))
	if err != nil {
		return PQAccountView{}, err
	}
	rec := pqAccount{
		Address: account.Hex(), Name: name, ChainID: chainID.Uint64(), Branch: uint8(pq.Own),
		Index: index, Generation: 0, Factory: entry.Factory.Hex(), Verifier: entry.Verifier.Hex(),
		PQKey: keys.SLH.Public(), ECDSASigner: keys.LegAddress().Hex(), GasKey: gasAddr.Hex(),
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
	// was taken meanwhile (a restore found it)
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
	seedID := req.SeedID
	if req.Words != "" {
		w.keyMu.Lock()
		seedID, err = w.storeOwnerSeed(req.Words, req.Passphrase, password, req.Confirmed)
		w.keyMu.Unlock()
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
	if err := w.savePQLocked(store); err != nil {
		return PQAccountView{}, err
	}
	logging.Info("Created a quantum-safe account", "index", index)
	return w.pqView(rec, nil), nil
}

// pqReceiveGas is a plain payment's gas to a quantum-safe account: 21,000
// and its receive(), cold, with room (spec §7.1 measures 1,491 under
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
// its way (spec §6.3).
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
}

func (w *Wallet) pqView(a pqAccount, balances map[string]*big.Int) PQAccountView {
	v := PQAccountView{ID: pqID(a), Name: a.Name, SeedID: a.SeedID, Index: a.Index, State: a.State, Address: a.Address, Restore: a.Restore}
	if b := balances[strings.ToLower(a.Address)]; b != nil {
		v.BalanceWei = b.String()
	}
	return v
}

// PQAccounts lists the quantum-safe accounts, with their balances when
// the node can tell.
func (w *Wallet) PQAccounts() ([]PQAccountView, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	list, err := w.pqAccounts()
	if err != nil {
		return nil, err
	}
	balances := map[string]*big.Int{}
	if ec, _, _, done, err := w.pqNode(); err == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		for _, a := range list {
			if b, err := ec.BalanceAt(ctx, util.HexToAddress(a.Address), nil); err == nil {
				balances[strings.ToLower(a.Address)] = b
			}
		}
		cancel()
		done()
	}
	out := make([]PQAccountView, 0, len(list))
	for _, a := range list {
		out = append(out, w.pqView(a, balances))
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

// pqPrice is the policy price (spec §8.4, D6): eth_gasPrice, raised only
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

// pqFloat is F, what the gas key holds for one transaction (spec §8.5): a
// one-call intent's up-front cost at the policy's maxGasPrice.
func pqFloat(e *pq.Deployment, price *big.Int) (*big.Int, error) {
	calls := []pq.Call{{Value: new(big.Int)}}
	in := &pq.Intent{Calls: calls, RefundReceiver: util.Address{1}}
	l, err := pq.ExecuteCalldataLen(in, true)
	if err != nil {
		return nil, err
	}
	g, err := pq.TotalGas(100_000, e.VerifyGasBound, pq.BaseGas(l, pq.PayeeOrigin), 0, calls)
	if err != nil {
		return nil, err
	}
	return new(big.Int).Mul(pq.IntentMaxGasPrice(price, nil), new(big.Int).SetUint64(g)), nil
}

// PQRefresh brings the quantum-safe accounts up to date with the chain:
// a deployment is checked once final, intents are followed, a move goes a
// step further. It needs the wallet unlocked: these sign.
func (w *Wallet) PQRefresh(password string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		return err
	}
	defer done()

	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return err
	}
	var errs []error
	for i := range store.Accounts {
		a := &store.Accounts[i]
		if a.ChainID != sc.chainID.Uint64() {
			continue
		}
		if err := w.refreshAccount(ctx, sc.ec, sc.caller, sc.chainID, sc.price, sc.head, a, password); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", pqID(*a), err))
			continue
		}
		if a.State == PQDeployed {
			entry, err := w.pqEntry(a)
			if err == nil {
				err = w.trackIntents(sc, a, &entry, password)
			}
			if err == nil && a.Restore == RestoreWaiting {
				_ = w.restoreBlock(a) // ends the wait once its cancel is final
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("%s: %w", pqID(*a), err))
			}
		}
	}
	if err := w.savePQLocked(store); err != nil {
		return err
	}
	// What the gas keys may need sent again while locked, as it is now
	go w.BackgroundRefresh()
	return errors.Join(errs...)
}

func (w *Wallet) refreshAccount(ctx context.Context, ec *client.Client, caller pq.Caller, chainID, price *big.Int, head uint64, a *pqAccount, password string) error {
	entry, err := w.pqEntry(a)
	if err != nil {
		return err
	}
	account := util.HexToAddress(a.Address)

	// A deployment in flight: final, checked; undone by a reorg, or failed,
	// back to waiting for its activation
	if a.State == PQDeploying {
		r, err := ec.TransactionReceipt(ctx, util.HexToHash(a.DeployTx))
		switch {
		case err == nil && r.Status != types.ReceiptStatusSuccessful:
			a.State, a.DeployTx = PQCreated, ""
		case err == nil && pq.IsFinal(r.BlockNumber.Uint64(), head, w.finalDepth()):
			code, err := ec.CodeAt(ctx, account, nil)
			if err != nil {
				return err
			}
			if !entry.IsAccountCode(code) {
				return fmt.Errorf("wallet: no genuine account at %s after its deployment", account.Hex())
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
			a.State, a.DeployedBlock = PQDeployed, r.BlockNumber.Uint64()
			logging.Info("A quantum-safe account is activated", "index", a.Index)
		case err != nil && !errors.Is(err, parallax.ErrNotFound):
			return err
		}
	}

	return nil
}

// adoptIfDeployed checks whether account a, not yet activated by this
// wallet, has genuine account code at its address already, and if so
// brings its record up to date as a restore does (resolve): its keys
// from signer(), the generation the phrase has them at, watch-only when
// it has none; anything signed elsewhere cancelled before a payment
// (RestoreCancel). One with the phrase's keys must pass the deployed
// account's check (PostDeployCheck), which runs on a nonce no real
// account reaches, before it is kept. It reports whether it was deployed.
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
	if got.State == PQDeployed {
		k, err := derivePQKeys(seed, a.ChainID, pq.Branch(a.Branch), a.Index, got.Generation)
		if err != nil {
			return false, err
		}
		defer k.wipe()
		if err := pq.PostDeployCheck(ctx, caller, account, k.AccountKeys, chainID, crypto.PubkeyToAddress(k.Gas.PublicKey), price, time.Now()); err != nil {
			return false, err
		}
	}
	a.State, a.Restore, a.DeployedBlock, a.DeployTx = got.State, got.Restore, got.DeployedBlock, ""
	a.Generation, a.PQKey, a.ECDSASigner, a.Verifier = got.Generation, got.PQKey, got.ECDSASigner, got.Verifier
	return true, nil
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

// PQActivateFrom activates an account by a payment from another of the
// wallet's accounts (spec §9.2: "the user can instead pay the deployment
// from another of their funded addresses"): a deployAndFund of amountWei,
// at least 0.01 LAX, and the gas key's float, after the dry run.
func (w *Wallet) PQActivateFrom(id, from, amountWei, password string) (SentTx, error) {
	if err := w.requireOpen(); err != nil {
		return SentTx{}, err
	}
	amount, err := parseWei(amountWei, ErrBadAmount)
	if err != nil {
		return SentTx{}, err
	}
	if amount.Cmp(minActivation) < 0 {
		return SentTx{}, ErrPQActivation
	}
	acc, err := w.find(from)
	if err != nil {
		return SentTx{}, err
	}
	ec, caller, chainID, done, err := w.pqNode()
	if err != nil {
		return SentTx{}, err
	}
	defer done()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	price, err := w.pqPrice(ctx, ec)
	if err != nil {
		return SentTx{}, err
	}

	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return SentTx{}, err
	}
	a, err := findPQ(&store, id)
	if err != nil {
		return SentTx{}, err
	}
	if a.State != PQCreated {
		return SentTx{}, fmt.Errorf("wallet: this account is %s already", a.State)
	}
	entry, err := w.pqEntry(a)
	if err != nil {
		return SentTx{}, err
	}
	// Deployed already, by the phrase elsewhere or by whoever ran what a
	// dry run showed its node: its nonce has moved past the dry run's
	// intents, which would fail it every time. Brought up to date as a
	// restore would, with nothing sent
	var deployed bool
	err = w.withSeed(a.SeedID, password, func(seed []byte) error {
		deployed, err = w.adoptIfDeployed(ctx, ec, caller, chainID, entry, seed, a, price)
		return err
	})
	if err != nil {
		return SentTx{}, err
	}
	if deployed {
		if err := w.savePQLocked(store); err != nil {
			return SentTx{}, err
		}
		logging.Info("A quantum-safe account to activate is deployed already", "index", a.Index, "state", a.State)
		return SentTx{}, ErrPQAlreadyActive
	}
	cost, err := w.activationCost(ctx, ec, &entry, a, acc.Address, price)
	if err != nil {
		return SentTx{}, err
	}
	var gasAddr util.Address
	err = w.withSeed(a.SeedID, password, func(seed []byte) error {
		k, err := derivePQKeys(seed, a.ChainID, pq.Branch(a.Branch), a.Index, a.Generation)
		if err != nil {
			return err
		}
		defer k.wipe()
		gasAddr = crypto.PubkeyToAddress(k.Gas.PublicKey)
		return pq.PreDeployDryRun(ctx, caller, &entry, k.AccountKeys, chainID, big.NewInt(int64(a.Generation)), gasAddr, price, time.Now())
	})
	if err != nil {
		return SentTx{}, err
	}
	bal, err := ec.PendingBalanceAt(ctx, acc.Address)
	if err != nil {
		return SentTx{}, err
	}
	need := new(big.Int).Add(amount, cost.fees)
	need.Add(need, cost.float)
	if bal.Cmp(need) < 0 {
		return SentTx{}, ErrInsufficientFee
	}

	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	nonce, err := ec.PendingNonceAt(ctx, acc.Address)
	if err != nil {
		return SentTx{}, err
	}
	send := func(tx *types.Transaction) (*types.Transaction, error) {
		signed, err := w.sign(acc, password, tx, chainID)
		if err != nil {
			return nil, err
		}
		if err := ec.SendTransaction(ctx, signed); err != nil {
			return nil, fmt.Errorf("wallet: the node refused the transaction: %w", err)
		}
		return signed, nil
	}
	deploy, err := send(types.NewTransaction(nonce, entry.Factory, amount, cost.deployGas, price, cost.deployCall))
	if err != nil {
		return SentTx{}, err
	}
	if a.Settings.FeeReserve {
		if _, err := send(types.NewTransaction(nonce+1, gasAddr, cost.float, 21_000, price, nil)); err != nil {
			logging.Warn("Failed to fund a quantum-safe account's fee reserve", "err", err)
		}
	}
	a.State, a.DeployTx = PQDeploying, deploy.Hash().Hex()
	if err := w.savePQLocked(store); err != nil {
		return SentTx{}, err
	}
	logging.Info("Activating a quantum-safe account from another account", "index", a.Index, "from", acc.Address)
	return SentTx{Hash: deploy.Hash().Hex(), Nonce: nonce}, nil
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
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	if err != nil {
		w.pq.mu.Unlock()
		return PQActivationQuote{}, err
	}
	a, err := findPQ(&store, id)
	if err != nil {
		w.pq.mu.Unlock()
		return PQActivationQuote{}, err
	}
	if a.State != PQCreated {
		w.pq.mu.Unlock()
		return PQActivationQuote{}, fmt.Errorf("wallet: this account is %s already", a.State)
	}
	acct := *a
	w.pq.mu.Unlock()
	entry, err := w.pqEntry(&acct)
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
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return "", err
	}
	a, err := findPQ(&store, id)
	if err != nil {
		return "", err
	}
	entry, err := w.pqEntry(a)
	if err != nil {
		return "", err
	}
	// Estimated from the factory itself: no payer need hold anything yet
	cost, err := w.activationCost(ctx, ec, &entry, a, entry.Factory, price)
	if err != nil {
		return "", err
	}
	if cost.needed.Cmp(minActivation) < 0 {
		return minActivation.String(), nil
	}
	return cost.needed.String(), nil
}
