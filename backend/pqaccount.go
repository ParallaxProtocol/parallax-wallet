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
// is stored. It isn't deployed then: it is deployed by the transaction
// that first funds it, a deposit address's first sweep or a payment from
// another of the user's accounts, and its own address is shown only once
// that deployment is final (§9.1). Until then it receives at deposit
// addresses, which also serve senders that send exactly 21,000 gas (§9.2).
//
// Lock order: w.pq.mu → w.keyMu → w.mu → the session. Keys are derived
// under keyMu; the node's checks and sends run with only w.pq.mu held.

var (
	ErrPQNoDeployment = errors.New("wallet: quantum-safe accounts aren't available on this network yet")
	ErrPQAccountGap   = errors.New("wallet: the last 20 quantum-safe accounts of this recovery phrase are unused: use one of them first")
	ErrPQDepositGap   = errors.New("wallet: 20 exchange addresses of this account haven't received anything yet: use one of them first")
	ErrPQNotDeployed  = errors.New("wallet: the quantum-safe account isn't activated yet")
	ErrPQActivation   = errors.New("wallet: an activation pays at least 0.01 LAX")
)

// How many unused accounts, or never-funded one-time deposit addresses,
// may come in a row: restore's gap (spec §6.2, §6.3, §9.2).
const pqGap = 20

// Sweep thresholds (spec §9.2): a deposit is swept once it holds 50 times
// its sweep's fee; the first sweep, which deploys the account, waits for 5
// times the deployment's cost.
const (
	sweepFeeMultiple   = 50
	deployCostMultiple = 5
)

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

	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return PQAccountView{}, err
	}

	// The next index for this phrase on this chain, across every entry
	// (spec §6.2), and the gap rule
	var mine []pqAccount
	for _, a := range store.Accounts {
		if a.SeedID == req.SeedID && req.SeedID != "" && a.ChainID == chainID.Uint64() && a.Branch == uint8(pq.Own) {
			mine = append(mine, a)
		}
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
	if err := pq.LivenessCheck(ctx, caller, &entry, keys.AccountKeys, pq.LivenessChecks); err != nil {
		return PQAccountView{}, err
	}
	if err := pq.PreDeployDryRun(ctx, caller, &entry, keys.AccountKeys, chainID, big.NewInt(0), gasAddr, price, now); err != nil {
		return PQAccountView{}, err
	}
	account, err := entry.Predict(keys.SLH.Public(), keys.LegAddress(), big.NewInt(0))
	if err != nil {
		return PQAccountView{}, err
	}

	// Everything passed: the phrase, then the account
	seedID := req.SeedID
	if req.Words != "" {
		w.keyMu.Lock()
		seedID, err = w.storeOwnerSeed(req.Words, req.Passphrase, password, req.Confirmed)
		w.keyMu.Unlock()
		if err != nil {
			return PQAccountView{}, err
		}
	}
	rec := pqAccount{
		Address: account.Hex(), Name: name, SeedID: seedID, ChainID: chainID.Uint64(), Branch: uint8(pq.Own),
		Index: index, Generation: 0, Factory: entry.Factory.Hex(), Verifier: entry.Verifier.Hex(),
		PQKey: keys.SLH.Public(), ECDSASigner: keys.LegAddress().Hex(), GasKey: gasAddr.Hex(),
		State: PQCreated, Created: now.Unix(), Settings: pqSettings{FeeReserve: true},
	}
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

// pqUsed reports whether an account has had anything: deployed, or a
// deposit address funded (spec §6.3).
func pqUsed(a pqAccount) bool {
	if a.State != PQCreated {
		return true
	}
	return slices.ContainsFunc(a.Deposits, func(d pqDeposit) bool { return d.Funded })
}

// pqID names an account to the frontend before its address may be shown.
func pqID(a pqAccount) string {
	return fmt.Sprintf("pq:%s:%d:%d:%d", a.SeedID, a.ChainID, a.Branch, a.Index)
}

// PQDepositView is one deposit address as the frontend shows it.
type PQDepositView struct {
	J          uint32 `json:"j"`
	Address    string `json:"address"`
	Kind       string `json:"kind"`
	Name       string `json:"name,omitempty"`
	BalanceWei string `json:"balanceWei"`
	Funded     bool   `json:"funded"`
}

// PQAccountView is a quantum-safe account as the frontend shows it. Its
// address is empty until its deployment is final (spec §9.1).
type PQAccountView struct {
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	SeedID     string          `json:"seedId"`
	Index      uint32          `json:"index"`
	State      string          `json:"state"`
	Address    string          `json:"address"`
	BalanceWei string          `json:"balanceWei"`
	Deposits   []PQDepositView `json:"deposits"`
	// ActivationWei is what the first deposit needs before it activates
	// the account (spec §9.2): set while it isn't deployed
	ActivationWei string `json:"activationWei,omitempty"`
	// Restore is "cancel" for a restored account that must cancel
	// anything pending before it sends, "waiting" until that's final
	Restore string `json:"restore,omitempty"`
	// Background: its deposits move into it while the wallet is locked
	Background bool `json:"background"`
}

func (w *Wallet) pqView(a pqAccount, balances map[string]*big.Int) PQAccountView {
	v := PQAccountView{ID: pqID(a), Name: a.Name, SeedID: a.SeedID, Index: a.Index, State: a.State, Deposits: []PQDepositView{}}
	v.Restore = a.Restore
	v.Background = a.Settings.SweepWhileLocked
	if a.State == PQDeployed || a.State == PQWatch {
		v.Address = a.Address
		if b := balances[strings.ToLower(a.Address)]; b != nil {
			v.BalanceWei = b.String()
		}
	}
	for _, d := range a.Deposits {
		dv := PQDepositView{J: d.J, Address: d.Address, Kind: d.Kind, Name: d.Name, Funded: d.Funded}
		if b := balances[strings.ToLower(d.Address)]; b != nil {
			dv.BalanceWei = b.String()
		}
		v.Deposits = append(v.Deposits, dv)
	}
	return v
}

// PQAccounts lists the quantum-safe accounts, with their balances and
// their deposit addresses' when the node can tell.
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
			for _, addr := range append([]string{a.Address}, depositAddrs(a)...) {
				if b, err := ec.BalanceAt(ctx, util.HexToAddress(addr), nil); err == nil {
					balances[strings.ToLower(addr)] = b
				}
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

func depositAddrs(a pqAccount) []string {
	out := make([]string, len(a.Deposits))
	for i, d := range a.Deposits {
		out[i] = d.Address
	}
	return out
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

// PQDepositAddress gives an account a deposit address: a one-time one for
// an exchange or a one-off payment, refused while 20 issued ones haven't
// been funded (spec §9.2); or a named one kept for a mining pool (§9.3).
func (w *Wallet) PQDepositAddress(id, kind, name, password string) (PQDepositView, error) {
	if err := w.requireOpen(); err != nil {
		return PQDepositView{}, err
	}
	if kind != DepositOneTime && kind != DepositPool {
		return PQDepositView{}, fmt.Errorf("wallet: unknown deposit address kind %q", kind)
	}
	name, err := cleanName(name)
	if err != nil {
		return PQDepositView{}, err
	}
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return PQDepositView{}, err
	}
	a, err := findPQ(&store, id)
	if err != nil {
		return PQDepositView{}, err
	}
	unfunded := 0
	for _, d := range a.Deposits {
		if d.Kind == DepositOneTime && !d.Funded {
			unfunded++
		}
	}
	if kind == DepositOneTime && unfunded >= pqGap {
		return PQDepositView{}, ErrPQDepositGap
	}
	j := uint32(len(a.Deposits))
	var addr util.Address
	err = w.withSeed(a.SeedID, password, func(seed []byte) error {
		p, err := pq.DepositPath(a.ChainID, pq.Branch(a.Branch), a.Index, j)
		if err != nil {
			return err
		}
		k, err := pq.DeriveECDSA(seed, p)
		if err != nil {
			return err
		}
		defer zeroPrivateKey(k)
		addr = crypto.PubkeyToAddress(k.PublicKey)
		return nil
	})
	if err != nil {
		return PQDepositView{}, err
	}
	d := pqDeposit{J: j, Address: addr.Hex(), Kind: kind, Name: name, Issued: time.Now().Unix()}
	// A pool pays every few hours, whether the wallet is unlocked or not:
	// its first address turns on moving deposits while locked, and keeping
	// the app running in the background (§10.4, D18)
	firstPool := kind == DepositPool && !slices.ContainsFunc(a.Deposits, func(d pqDeposit) bool { return d.Kind == DepositPool })
	if firstPool {
		a.Settings.SweepWhileLocked = true
	}
	a.Deposits = append(a.Deposits, d)
	if err := w.savePQLocked(store); err != nil {
		return PQDepositView{}, err
	}
	if firstPool {
		w.keepRunningForPool()
	}
	// The background signer learns of the new address (it reads the
	// store, which this holds the lock of)
	go w.BackgroundRefresh()
	return PQDepositView{J: d.J, Address: d.Address, Kind: d.Kind, Name: d.Name, BalanceWei: "0"}, nil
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

// pqSend signs tx with key and sends it, kept for resending first (B2).
func (w *Wallet) pqSend(ctx context.Context, ec *client.Client, key *ecdsa.PrivateKey, chainID *big.Int, tx *types.Transaction) (*types.Transaction, error) {
	signed, err := types.SignTx(tx, types.LatestSignerForChainID(chainID), key)
	if err != nil {
		return nil, err
	}
	undo, err := w.recordPending(signed, crypto.PubkeyToAddress(key.PublicKey))
	if err != nil {
		return nil, err
	}
	if err := ec.SendTransaction(ctx, signed); err != nil {
		undo()
		return nil, fmt.Errorf("wallet: the node refused the transaction: %w", err)
	}
	return signed, nil
}

// PQRefresh brings the quantum-safe accounts up to date with the chain:
// deposit addresses that received are marked and swept, the first sweep
// deploying its account; a deployment is checked and its address shown
// once final. It needs the wallet unlocked: sweeps sign.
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
	// A move of plain accounts into one of them, a step further
	if store.Migration != nil && store.Migration.Stage != MoveDone {
		if err := w.moveStep(sc, &store, password); err != nil {
			errs = append(errs, fmt.Errorf("move: %w", err))
		}
	}
	// LAX that reached a retired account later: offered to move
	w.noticeRetired(sc, store.Retired)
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

	// A deployment in flight: final, checked, shown; undone by a reorg, or
	// failed, back to waiting for its first funds
	if a.State == PQDeploying {
		r, err := ec.TransactionReceipt(ctx, util.HexToHash(a.DeployTx))
		switch {
		case err == nil && r.Status != types.ReceiptStatusSuccessful:
			a.State, a.DeployTx = PQCreated, ""
		case err == nil && pq.IsFinal(r.BlockNumber.Uint64(), head):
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

	// The deposit addresses: marked once they've received, swept
	for i := range a.Deposits {
		d := &a.Deposits[i]
		addr := util.HexToAddress(d.Address)
		bal, err := ec.BalanceAt(ctx, addr, nil)
		if err != nil {
			return err
		}
		nonce, err := ec.NonceAt(ctx, addr, nil)
		if err != nil {
			return err
		}
		if bal.Sign() > 0 || nonce > 0 {
			d.Funded = true
		}
		if bal.Sign() == 0 {
			continue
		}
		// A sweep sent and not yet in a block: wait for it
		if pn, err := ec.PendingNonceAt(ctx, addr); err != nil || pn != nonce {
			continue
		}
		if err := w.sweep(ctx, ec, caller, chainID, price, a, d, bal, &entry, password); err != nil {
			return err
		}
	}
	// Outboxes paid by the account: on to their exchanges (§8.10)
	return w.forwardOutboxes(ctx, ec, chainID, price, a, password)
}

// sweep moves a deposit into its account: deploying it with the first
// funds (spec §9.2), the gas key's float sent in the same broadcast
// (§8.5); a deployed account's, once worth its fee.
func (w *Wallet) sweep(ctx context.Context, ec *client.Client, caller pq.Caller, chainID, price *big.Int, a *pqAccount, d *pqDeposit, bal *big.Int, entry *pq.Deployment, password string) error {
	from := util.HexToAddress(d.Address)
	account := util.HexToAddress(a.Address)
	if a.State == PQDeploying {
		return nil // its first funds are on their way
	}
	return w.withSeed(a.SeedID, password, func(seed []byte) error {
		p, err := pq.DepositPath(a.ChainID, pq.Branch(a.Branch), a.Index, d.J)
		if err != nil {
			return err
		}
		key, err := pq.DeriveECDSA(seed, p)
		if err != nil {
			return err
		}
		defer zeroPrivateKey(key)
		nonce, err := ec.PendingNonceAt(ctx, from)
		if err != nil {
			return err
		}

		if a.State == PQDeployed {
			gas, err := ec.EstimateGas(ctx, parallax.CallMsg{From: from, To: &account, Value: big.NewInt(1)})
			if err != nil {
				return err
			}
			gas += gas / 10
			fee := new(big.Int).Mul(price, new(big.Int).SetUint64(gas))
			if bal.Cmp(new(big.Int).Mul(fee, big.NewInt(sweepFeeMultiple))) < 0 {
				return nil
			}
			_, err = w.pqSend(ctx, ec, key, chainID, types.NewTransaction(nonce, account, new(big.Int).Sub(bal, fee), gas, price, nil))
			return err
		}

		// The first funds: deploy with them, if they're enough
		cost, err := w.activationCost(ctx, ec, entry, a, from, price)
		if err != nil {
			return err
		}
		if bal.Cmp(cost.needed) < 0 {
			return nil // waits; the frontend says how much it needs
		}
		k, err := derivePQKeys(seed, a.ChainID, pq.Branch(a.Branch), a.Index, a.Generation)
		if err != nil {
			return err
		}
		defer k.wipe()
		// The dry run again, against the chain as it is now
		gasAddr := crypto.PubkeyToAddress(k.Gas.PublicKey)
		if err := pq.PreDeployDryRun(ctx, caller, entry, k.AccountKeys, chainID, big.NewInt(int64(a.Generation)), gasAddr, price, time.Now()); err != nil {
			return err
		}
		value := new(big.Int).Sub(bal, cost.fees)
		value.Sub(value, cost.float)
		deploy := types.NewTransaction(nonce, entry.Factory, value, cost.deployGas, price, cost.deployCall)
		// One broadcast: both are in the pool before either is mined, so
		// the deposit's key is out for about a block (spec §9.2)
		sent, err := w.pqSend(ctx, ec, key, chainID, deploy)
		if err != nil {
			return err
		}
		if a.Settings.FeeReserve {
			if _, err := w.pqSend(ctx, ec, key, chainID, types.NewTransaction(nonce+1, gasAddr, cost.float, 21_000, price, nil)); err != nil {
				logging.Warn("Failed to fund a quantum-safe account's fee reserve", "err", err)
			}
		}
		a.State, a.DeployTx = PQDeploying, sent.Hash().Hex()
		logging.Info("Activating a quantum-safe account from its first deposit", "index", a.Index)
		return nil
	})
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
	needed     *big.Int // the least a first deposit must hold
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
		undo, err := w.recordPending(signed, acc.Address)
		if err != nil {
			return nil, err
		}
		if err := ec.SendTransaction(ctx, signed); err != nil {
			undo()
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

// PQActivationNeeded is what a first deposit must hold to activate an
// account: shown on the Receive page before activation (implementation
// plan §4.5).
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
	// Estimated from the factory itself: no deposit need hold anything yet
	cost, err := w.activationCost(ctx, ec, &entry, a, entry.Factory, price)
	if err != nil {
		return "", err
	}
	if cost.needed.Cmp(minActivation) < 0 {
		return minActivation.String(), nil
	}
	return cost.needed.String(), nil
}
