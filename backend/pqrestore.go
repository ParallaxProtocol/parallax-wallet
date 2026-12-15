// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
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
	"github.com/awnumar/memguard"
	"github.com/tyler-smith/go-bip39"
)

// Restore (docs/virtual-sphincsplus-spec.md §18): an owner phrase recovers every
// quantum-safe account it made, on every deployment-list entry, with no
// state kept anywhere else. Accounts are found by index with a gap of 20
// over all entries at once; a deployed one's keys are found from its
// signer(); an undeployed one counts as used when its address or its gas
// key shows any activity, tokens included. The received branch is found through Rotated events. A
// restored account may have intents signed elsewhere still waiting, so it
// sends nothing until "cancel anything pending" is final.

const (
	// pqMaxIndex bounds i, r and g (spec §6.2)
	pqMaxIndex = 1000
	// pqRestoreTimeout bounds a whole restore: a key search through every
	// generation is the slow part
	pqRestoreTimeout = 10 * time.Minute
)

// Restore states of an account (pqAccount.Restore).
const (
	RestoreCancel  = "cancel"  // restored: anything pending must be cancelled first
	RestoreWaiting = "waiting" // its cancel sent: new payments wait until it's final
)

var (
	ErrPQNothingFound    = errors.New("wallet: no quantum-safe accounts were found for this recovery phrase on this network")
	ErrPQRestorePending  = errors.New("wallet: this account was restored: cancel anything it may have pending first")
	ErrPQRestoreWaiting  = errors.New("wallet: this account can't send until its cancel is final")
	ErrPQRestoreNotAsked = errors.New("wallet: this account has nothing to cancel")
)

// PQRestoreRequest restores from a phrase in the wallet (SeedID) or typed
// back (Words and its Passphrase).
type PQRestoreRequest struct {
	SeedID     string `json:"seedId"`
	Words      string `json:"words"`
	Passphrase string `json:"passphrase"`
	// DryRun only looks: what the phrase's accounts are, and what they
	// hold, with nothing stored, for a phrase import to show before its
	// last step (the restore proper follows it)
	DryRun bool `json:"dryRun"`
	// Names are the names the accounts it adds take, in the order found
	// (the dry run's): "Account N" as the app numbers new accounts. One
	// past them is added unnamed.
	Names []string `json:"names"`
	// Pick, when given, is the addresses of the accounts not yet in the
	// wallet to add, as the user picked them from the dry run; the others
	// stay out. Names then go to those picked, in the order found. Those
	// already in the wallet are brought up to date whatever it holds. Nil
	// adds every account found
	Pick []string `json:"pick"`
}

// PQRestoreResult is what a restore found: the phrase's ERC-8499
// fingerprint, to check against the one written down, and the accounts
// added or brought up to date.
type PQRestoreResult struct {
	Fingerprint string          `json:"fingerprint"`
	Accounts    []PQAccountView `json:"accounts"`
	// Known are those already in the wallet
	Known int `json:"known"`
}

// restoreScan is one restore's view of the chain.
type restoreScan struct {
	ctx     context.Context
	ec      *client.Client
	caller  pq.Caller
	chainID uint64
	entries []pq.Deployment
	w       *Wallet
}

// found is an account a restore found.
type found struct {
	branch   pq.Branch
	index    uint32
	entry    pq.Deployment
	address  util.Address
	deployed bool
}

// PQRestore finds a phrase's quantum-safe accounts on this chain and adds
// them to the wallet; a typed phrase is kept only if it made any.
func (w *Wallet) PQRestore(req PQRestoreRequest, password string) (PQRestoreResult, error) {
	if err := w.requireOpen(); err != nil {
		return PQRestoreResult{}, err
	}
	if (req.Words == "") == (req.SeedID == "") {
		return PQRestoreResult{}, errors.New("wallet: restore from a phrase in the wallet or one typed back")
	}
	ec, caller, chainID, done, err := w.pqNode()
	if err != nil {
		return PQRestoreResult{}, err
	}
	defer done()
	list, err := w.pqDeployments()
	if err != nil {
		return PQRestoreResult{}, err
	}
	entries := list.ForChain(chainID.Uint64())
	if len(entries) == 0 {
		return PQRestoreResult{}, ErrPQNoDeployment
	}

	// The seed, and for a typed phrase the wallet's own copy if it has one
	seedID := req.SeedID
	var seed *memguard.LockedBuffer
	var words, pass string
	if req.Words != "" {
		words = strings.Join(strings.Fields(req.Words), " ")
		if pass, err = normPassphrase(req.Passphrase); err != nil {
			return PQRestoreResult{}, err
		}
		raw, err := bip39.NewSeedWithErrorChecking(words, pass)
		if err != nil {
			return PQRestoreResult{}, ErrBadMnemonic
		}
		seed = memguard.NewBufferFromBytes(raw)
		if seedID, err = w.seedIDOf(words, pass); err != nil {
			return PQRestoreResult{}, err
		}
	} else {
		err = w.underKeyMu(func() (err error) {
			seed, err = w.ownerSeed(req.SeedID, password)
			return err
		})
		if err != nil {
			return PQRestoreResult{}, err
		}
	}
	defer seed.Destroy()

	// Ends as the wallet locks, as every operation that derives the
	// accounts' keys with the password given does
	ctx, cancel, err := w.pqContext(pqRestoreTimeout)
	if err != nil {
		return PQRestoreResult{}, err
	}
	defer cancel()
	// What each entry lists is what's on chain (spec §17): one from another
	// build, or a node serving other code, would have restore look where no
	// account of the phrase is and say it found nothing
	for i := range entries {
		if err := entries[i].CheckCode(func(x util.Address) ([]byte, error) { return ec.CodeAt(ctx, x, nil) }); err != nil {
			return PQRestoreResult{}, err
		}
	}
	s := &restoreScan{ctx: ctx, ec: ec, caller: caller, chainID: chainID.Uint64(), entries: entries, w: w}
	fp, err := restoreFingerprint(seed.Bytes())
	if err != nil {
		return PQRestoreResult{}, err
	}
	accounts, err := s.scan(seed.Bytes())
	if err != nil {
		return PQRestoreResult{}, err
	}
	// Whether the phrase owns quantum-safe accounts is known now, found or
	// not: its Ledger Live accounts at their ECDSA legs' paths are kept as
	// it's imported, or its accounts are found, only if it does (seed.go,
	// legReserved), and while nobody has looked
	w.noteLegOwner(words, pass, seedID, len(accounts) > 0)
	if len(accounts) == 0 {
		return PQRestoreResult{Fingerprint: fp, Accounts: []PQAccountView{}}, ErrPQNothingFound
	}
	// Each one's current keys, from the chain
	var recs []pqAccount
	for _, f := range accounts {
		rec, err := s.resolve(seed.Bytes(), f)
		if err != nil {
			return PQRestoreResult{}, err
		}
		recs = append(recs, rec)
	}

	if req.DryRun {
		return w.restorePreview(s, fp, recs)
	}

	// An account the wallet has but didn't activate, found deployed, is
	// taken as an activation that finds it so takes it (adoptIfDeployed):
	// the deployed account's check with the phrase's keys first. The
	// store is read here without opMu, so the merge adopts only those
	// checked (or watch-only, with nothing to check), and only should they
	// still wait for an activation then
	checked := map[restoredKey]bool{}
	if seedID != "" {
		have, err := w.pqAccounts()
		if err != nil {
			return PQRestoreResult{}, err
		}
		var price *big.Int
		for _, rec := range recs {
			// Waiting for its activation, or on its way, which may come to
			// nothing by the merge
			if rec.State == PQCreated || !slices.ContainsFunc(have, func(a pqAccount) bool {
				return (a.State == PQCreated || a.State == PQDeploying) &&
					a.SeedID == seedID && a.ChainID == rec.ChainID && a.Branch == rec.Branch && a.Index == rec.Index
			}) {
				continue
			}
			if rec.State == PQDeployed {
				if price == nil {
					if price, err = w.pqPrice(ctx, ec); err != nil {
						return PQRestoreResult{}, err
					}
				}
				if err := postDeployCheck(ctx, caller, chainID, seed.Bytes(), rec, price); err != nil {
					return PQRestoreResult{}, err
				}
			}
			checked[keyOfRestored(rec)] = true
		}
	}

	// Found: a typed phrase is kept now
	if seedID == "" {
		err = w.underKeyMu(func() (err error) {
			seedID, err = w.storeRestoredSeed(words, pass, password)
			return err
		})
		if err != nil {
			return PQRestoreResult{}, err
		}
	}
	return w.mergeRestored(seedID, fp, recs, req.Names, req.Pick, checked)
}

// restoredKey names an account of a phrase: its chain, branch and index.
type restoredKey struct {
	chainID uint64
	branch  uint8
	index   uint32
}

func keyOfRestored(a pqAccount) restoredKey {
	return restoredKey{chainID: a.ChainID, branch: a.Branch, index: a.Index}
}

// noteLegOwner notes what a restore found of a phrase, typed (words) or
// in the wallet (seedID, "" for a typed one it doesn't hold): whether it
// owns quantum-safe accounts, for the scans and picks of its Ledger Live
// accounts (legsTaken, typedLegsTaken). Nothing once the wallet has locked
// (forget): what's noted is dropped then, and a note landing after would
// outlive it, a typed phrase's fingerprint among it. The check and the
// notes are under w.mu, which forget takes to lock before it drops them.
func (w *Wallet) noteLegOwner(words, pass, seedID string, owns bool) {
	var fp string
	if words != "" {
		if f, err := phraseFingerprint(words, pass); err == nil {
			fp = f
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.metaOpen {
		return
	}
	if fp != "" {
		w.pq.typedOwners.Store(fp, owns)
	}
	if seedID != "" {
		w.pq.seedOwners.Store(seedID, owns)
	}
}

// restoreFingerprint is the phrase's ERC-8499 fingerprint: of the mainnet
// account-0 key, whatever the chain.
func restoreFingerprint(seed []byte) (string, error) {
	material, err := pq.SLHSeed(seed, pq.MainnetChainID, pq.Own, 0, 0)
	if err != nil {
		return "", err
	}
	defer clear(material)
	k, err := pq.NewSLHKey(material)
	if err != nil {
		return "", err
	}
	defer k.Wipe()
	return pq.Fingerprint(k.Public()), nil
}

// seedIDOf is the vault's phrase with these words, "" if it has none.
func (w *Wallet) seedIDOf(words, passphrase string) (string, error) {
	entropy, err := entropyFromWords(words)
	if err != nil {
		return "", err
	}
	defer clear(entropy)
	fp, err := fingerprint(entropy, passphrase)
	if err != nil {
		return "", err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for id, s := range w.meta.Seeds {
		if s.Fingerprint == fp {
			return id, nil
		}
	}
	return "", nil
}

// storeRestoredSeed keeps a typed phrase that made accounts. It's backed
// up already: it was just typed from its backup. The caller holds keyMu.
func (w *Wallet) storeRestoredSeed(words, passphrase, password string) (string, error) {
	entropy, err := entropyFromWords(words)
	if err != nil {
		return "", err
	}
	defer clear(entropy)
	id, _, err := w.storeSeed(entropy, passphrase, nil, password, true, nil)
	return id, err
}

// active reports whether an address has had anything: code, LAX, a nonce,
// or any history (a token received included).
func (s *restoreScan) active(addr util.Address) (bool, error) {
	if code, err := s.ec.CodeAt(s.ctx, addr, nil); err != nil {
		return false, err
	} else if len(code) > 0 {
		return true, nil
	}
	if bal, err := s.ec.BalanceAt(s.ctx, addr, nil); err != nil {
		return false, err
	} else if bal.Sign() > 0 {
		return true, nil
	}
	if n, err := s.ec.NonceAt(s.ctx, addr, nil); err != nil {
		return false, err
	} else if n > 0 {
		return true, nil
	}
	return s.w.node.addressSeen(s.ctx, s.ec, addr)
}

// scan walks both branches of the phrase: own accounts by i, gap 20 over
// every entry; received accounts by r, through Rotated.
func (s *restoreScan) scan(seed []byte) ([]found, error) {
	var out []found
	gap := 0
	for i := uint32(0); i < pqMaxIndex && gap < pqGap; i++ {
		f, used, err := s.ownAt(seed, i)
		if err != nil {
			return nil, err
		}
		if !used {
			gap++
			continue
		}
		gap = 0
		out = append(out, f)
	}
	gap = 0
	for r := uint32(0); r < pqMaxIndex && gap < pqGap; r++ {
		f, ok, err := s.receivedAt(seed, r)
		if err != nil {
			return nil, err
		}
		if !ok {
			gap++
			continue
		}
		gap = 0
		out = append(out, f)
	}
	return out, nil
}

// ownAt checks own account i: its generation-0 address under each entry,
// and its gas key.
func (s *restoreScan) ownAt(seed []byte, i uint32) (found, bool, error) {
	k, err := derivePQKeys(seed, s.chainID, pq.Own, i, 0)
	if err != nil {
		return found{}, false, err
	}
	defer k.wipe()
	f := found{branch: pq.Own, index: i}
	used := false
	var activeEntry *pq.Deployment
	for idx := range s.entries {
		e := s.entries[idx]
		addr, err := e.Predict(k.PQKey(), k.LegAddress(), big.NewInt(0))
		if err != nil {
			return found{}, false, err
		}
		code, err := s.ec.CodeAt(s.ctx, addr, nil)
		if err != nil {
			return found{}, false, err
		}
		if e.IsAccountCode(code) {
			f.entry, f.address, f.deployed, used = e, addr, true, true
			break
		}
		if ok, err := s.active(addr); err != nil {
			return found{}, false, err
		} else if ok && activeEntry == nil {
			activeEntry, used = &s.entries[idx], true
		}
	}
	if gasActive, err := s.active(crypto.PubkeyToAddress(k.Gas.PublicKey)); err != nil {
		return found{}, false, err
	} else if gasActive {
		used = true
	}
	if !used || f.deployed {
		return f, used, nil
	}
	// Not deployed: under the entry its address had activity at (a
	// reorganisation undid its deployment), else the newest
	if activeEntry != nil {
		f.entry = *activeEntry
	} else {
		f.entry = s.newest()
	}
	if f.address, err = f.entry.Predict(k.PQKey(), k.LegAddress(), big.NewInt(0)); err != nil {
		return found{}, false, err
	}
	return f, true, nil
}

// newest is the entry new accounts are made under: the last not deprecated.
func (s *restoreScan) newest() pq.Deployment {
	for i := len(s.entries) - 1; i >= 0; i-- {
		if s.entries[i].Deprecated == pq.DeprecatedNone {
			return s.entries[i]
		}
	}
	return s.entries[len(s.entries)-1]
}

// receivedAt looks for received account r: a Rotated event naming its
// generation-0 SLH-DSA key and ECDSA leg, with a listed entry's verifier,
// from an account with that entry's code. Rotated alone proves nothing:
// any account can rotate to a key it doesn't hold, through a verifier
// that accepts anything and with no ECDSA leg. Naming the leg takes the
// leg's signature, which only the phrase gives. Of several, the newest
// that still has the key is taken, else the newest.
func (s *restoreScan) receivedAt(seed []byte, r uint32) (found, bool, error) {
	material, err := pq.SLHSeed(seed, s.chainID, pq.Received, r, 0)
	if err != nil {
		return found{}, false, err
	}
	key, err := pq.NewSLHKey(material)
	clear(material)
	if err != nil {
		return found{}, false, err
	}
	pk := pq.AccountKey(key.Public())
	hash := crypto.Keccak256Hash(pk)
	key.Wipe()
	legPath, err := pq.ECDSALegPath(s.chainID, pq.Received, r, 0)
	if err != nil {
		return found{}, false, err
	}
	legKey, err := pq.DeriveECDSA(seed, legPath)
	if err != nil {
		return found{}, false, err
	}
	leg := crypto.PubkeyToAddress(legKey.PublicKey)
	zeroPrivateKey(legKey)
	logs, err := s.ec.FilterLogs(s.ctx, parallax.FilterQuery{
		FromBlock: big.NewInt(0),
		Topics:    [][]util.Hash{{pq.AccountABI.Events["Rotated"].ID}, {hash}, {util.BytesToHash(leg.Bytes())}},
	})
	if err != nil {
		return found{}, false, err
	}
	var newest *found
	for i := len(logs) - 1; i >= 0; i-- {
		f, ok, err := s.receivedLog(logs[i], r, pk, leg)
		if err != nil {
			return found{}, false, err
		}
		if !ok {
			continue
		}
		if newest == nil {
			newest = &f
		}
		data, _ := pq.AccountABI.Pack("signer")
		ret, err := s.caller.Call(s.ctx, pq.CallMsg{To: f.address, Data: data}, nil)
		if err != nil {
			return found{}, false, err
		}
		if signer, err := pq.UnpackSigner(ret); err == nil && signer.ECDSASigner == leg && bytes.Equal(signer.PQKey, pk) {
			return f, true, nil
		}
	}
	if newest == nil {
		return found{}, false, nil
	}
	return *newest, true, nil
}

// receivedLog checks one Rotated log receivedAt found: emitted with the
// key pk and leg it filtered on, a listed entry's verifier, by an account
// with that entry's code.
func (s *restoreScan) receivedLog(l types.Log, r uint32, pk []byte, leg util.Address) (found, bool, error) {
	if len(l.Topics) != 3 || l.Topics[2] != util.BytesToHash(leg.Bytes()) {
		return found{}, false, nil
	}
	vals, err := pq.AccountABI.Unpack("Rotated", l.Data)
	if err != nil || len(vals) != 3 {
		return found{}, false, nil
	}
	verifier, ok1 := vals[0].(util.Address)
	key, ok2 := vals[1].([]byte)
	if !ok1 || !ok2 || !bytes.Equal(key, pk) {
		return found{}, false, nil
	}
	var code []byte
	for _, e := range s.entries {
		if e.Verifier != verifier {
			continue
		}
		if code == nil {
			if code, err = s.ec.CodeAt(s.ctx, l.Address, nil); err != nil {
				return found{}, false, err
			}
		}
		if e.IsAccountCode(code) {
			return found{branch: pq.Received, index: r, entry: e, address: l.Address, deployed: true}, true, nil
		}
	}
	return found{}, false, nil
}

// resolve makes an account's record: a deployed one's keys found from its
// signer() (spec §18 step 2), watch-only when the phrase has none of them.
func (s *restoreScan) resolve(seed []byte, f found) (pqAccount, error) {
	gasPath, err := pq.GasKeyPath(s.chainID, f.branch, f.index)
	if err != nil {
		return pqAccount{}, err
	}
	gasKey, err := pq.DeriveECDSA(seed, gasPath)
	if err != nil {
		return pqAccount{}, err
	}
	gasAddr := crypto.PubkeyToAddress(gasKey.PublicKey)
	zeroPrivateKey(gasKey)
	rec := pqAccount{
		Address: f.address.Hex(), ChainID: s.chainID, Branch: uint8(f.branch), Index: f.index,
		Factory: f.entry.Factory.Hex(), Verifier: f.entry.Verifier.Hex(), GasKey: gasAddr.Hex(),
		State: PQCreated, Created: time.Now().Unix(), Settings: pqSettings{FeeReserve: true},
	}
	if !f.deployed {
		k, err := derivePQKeys(seed, s.chainID, f.branch, f.index, 0)
		if err != nil {
			return pqAccount{}, err
		}
		defer k.wipe()
		rec.PQKey, rec.ECDSASigner = k.PQKey(), k.LegAddress().Hex()
		return rec, nil
	}

	data, _ := pq.AccountABI.Pack("signer")
	ret, err := s.caller.Call(s.ctx, pq.CallMsg{To: f.address, Data: data}, nil)
	if err != nil {
		return pqAccount{}, err
	}
	signer, err := pq.UnpackSigner(ret)
	if err != nil {
		return pqAccount{}, err
	}
	rec.State, rec.Verifier = PQDeployed, signer.Verifier.Hex()
	rec.PQKey, rec.ECDSASigner = signer.PQKey, signer.ECDSASigner.Hex()
	rec.DeployedBlock = s.deployedBlock(f)
	rec.Restore = RestoreCancel
	g, ok, err := s.generationOf(seed, f, signer)
	if err != nil {
		return pqAccount{}, err
	}
	if !ok {
		rec.State, rec.Restore = PQWatch, ""
		logging.Warn("A restored quantum-safe account's keys aren't this phrase's: watch-only", "branch", f.branch, "index", f.index)
		return rec, nil
	}
	rec.Generation = g
	// The account's nonce as found: a cancel kept from before (an earlier
	// life of the account here, removed since) is below it, and isn't this
	// restore's (keptRestoreCancel)
	if rec.RestoreNonce, err = s.accountNonce(f.address); err != nil {
		return pqAccount{}, err
	}
	return rec, nil
}

// accountNonce is the account's nonce() at the latest block.
func (s *restoreScan) accountNonce(account util.Address) (uint64, error) {
	ret, err := s.caller.Call(s.ctx, pq.CallMsg{To: account, Data: pq.AccountABI.Methods["nonce"].ID}, nil)
	if err != nil {
		return 0, err
	}
	if len(ret) != 32 {
		return 0, fmt.Errorf("wallet: unreadable nonce from %s", account.Hex())
	}
	n := new(big.Int).SetBytes(ret)
	if !n.IsUint64() {
		return 0, fmt.Errorf("wallet: nonce out of range at %s", account.Hex())
	}
	return n.Uint64(), nil
}

// generationOf finds the generation whose keys are the account's: the one
// signer() names first, else every one, the ECDSA leg (cheap) checked
// before the SLH-DSA key (slow).
func (s *restoreScan) generationOf(seed []byte, f found, signer *pq.Signer) (uint32, bool, error) {
	matches := func(g uint32) (bool, error) {
		p, err := pq.ECDSALegPath(s.chainID, f.branch, f.index, g)
		if err != nil {
			return false, err
		}
		leg, err := pq.DeriveECDSA(seed, p)
		if err != nil {
			return false, err
		}
		legAddr := crypto.PubkeyToAddress(leg.PublicKey)
		zeroPrivateKey(leg)
		if legAddr != signer.ECDSASigner {
			return false, nil
		}
		material, err := pq.SLHSeed(seed, s.chainID, f.branch, f.index, g)
		if err != nil {
			return false, err
		}
		defer clear(material)
		k, err := pq.NewSLHKey(material)
		if err != nil {
			return false, err
		}
		defer k.Wipe()
		return bytes.Equal(pq.AccountKey(k.Public()), signer.PQKey), nil
	}
	if kg := signer.KeyGeneration; kg != nil && kg.IsUint64() && kg.Uint64() < pqMaxIndex {
		if ok, err := matches(uint32(kg.Uint64())); err != nil || ok {
			return uint32(kg.Uint64()), ok, err
		}
	}
	for g := uint32(0); g < pqMaxIndex; g++ {
		if err := s.ctx.Err(); err != nil {
			return 0, false, err
		}
		if ok, err := matches(g); err != nil || ok {
			return g, ok, err
		}
	}
	return 0, false, nil
}

// deployedBlock is where the factory deployed the account (its
// AccountDeployed event), 0 when it can't be found: history and intent
// tracking then look from the start.
func (s *restoreScan) deployedBlock(f found) uint64 {
	logs, err := s.ec.FilterLogs(s.ctx, parallax.FilterQuery{
		FromBlock: big.NewInt(0),
		Addresses: []util.Address{f.entry.Factory},
		Topics:    [][]util.Hash{{pq.FactoryABI.Events["AccountDeployed"].ID}, {util.BytesToHash(f.address.Bytes())}},
	})
	if err != nil || len(logs) == 0 {
		return 0
	}
	return logs[len(logs)-1].BlockNumber
}

// mergeRestored adds what a restore found, or brings an account already
// in the wallet up to date with the chain. It takes w.pq.opMu: no
// operation is half way through an account it changes. checked are the
// accounts found deployed whose check passed (postDeployCheck), or found
// watch-only: only those are adopted by one in the wallet that waits for
// its activation. One on its way here is left to the engine.
func (w *Wallet) mergeRestored(seedID, fp string, recs []pqAccount, names, pick []string, checked map[restoredKey]bool) (PQRestoreResult, error) {
	w.pq.opMu.Lock()
	defer w.pq.opMu.Unlock()
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return PQRestoreResult{}, err
	}
	res := PQRestoreResult{Fingerprint: fp, Accounts: []PQAccountView{}}
	for _, rec := range recs {
		rec.SeedID = seedID
		i := -1
		for j, a := range store.Accounts {
			if a.SeedID == seedID && a.ChainID == rec.ChainID && a.Branch == rec.Branch && a.Index == rec.Index {
				i = j
			}
		}
		if i < 0 {
			// Not picked: left out, as an account of the phrase not looked for
			if pick != nil && !slices.ContainsFunc(pick, func(p string) bool { return strings.EqualFold(p, rec.Address) }) {
				continue
			}
			for _, a := range store.Accounts {
				if strings.EqualFold(a.Address, rec.Address) {
					return PQRestoreResult{}, fmt.Errorf("%w: %s", ErrAccountExists, rec.Address)
				}
			}
			if len(names) > 0 {
				rec.Name, _ = cleanName(names[0])
				names = names[1:]
			}
			rec.Added = nextAdded()
			store.Accounts = append(store.Accounts, rec)
			// Brought back: no longer a removed one
			store.Removed = slices.DeleteFunc(store.Removed, func(r pqRemoved) bool {
				return r.SeedID == rec.SeedID && r.ChainID == rec.ChainID && r.Branch == rec.Branch && r.Index == rec.Index
			})
			res.Accounts = append(res.Accounts, w.pqView(rec, nil, nil))
			continue
		}
		// Already here: what the chain says now, its own records kept
		a := &store.Accounts[i]
		res.Known++
		// Not activated here, found deployed (by the phrase elsewhere, or
		// under an older entry): taken as an activation that finds it
		// deployed takes it (adoptIfDeployed), wherever it is and with the
		// entry's verifier, the keys the chain names, and anything signed
		// elsewhere cancelled first, once its check passed (PQRestore):
		// one waiting or on its way as PQRestore looked, which includes
		// one on its way then and back to waiting since. One not checked
		// (neither, as PQRestore looked) is left as it is: an activation
		// takes it then. One on its way here now is the engine's to follow
		// (followDeployment), which takes it so itself
		if a.State == PQCreated && rec.State != PQCreated {
			if checked[keyOfRestored(rec)] {
				adoptRestored(a, rec)
			}
			res.Accounts = append(res.Accounts, w.pqView(*a, nil, nil))
			continue
		}
		if a.State == PQDeploying {
			res.Accounts = append(res.Accounts, w.pqView(*a, nil, nil))
			continue
		}
		// What the chain says of another address never changes this one's
		// keys, nor makes it watch-only
		if !strings.EqualFold(a.Address, rec.Address) {
			res.Accounts = append(res.Accounts, w.pqView(*a, nil, nil))
			continue
		}
		if rec.State == PQWatch {
			a.State = PQWatch
		}
		if rec.State == PQDeployed && rec.Generation != a.Generation {
			a.Generation, a.PQKey, a.ECDSASigner, a.Verifier = rec.Generation, rec.PQKey, rec.ECDSASigner, rec.Verifier
		}
		res.Accounts = append(res.Accounts, w.pqView(*a, nil, nil))
	}
	if err := w.savePQLocked(store); err != nil {
		return PQRestoreResult{}, err
	}
	logging.Info("Restored quantum-safe accounts", "new", len(res.Accounts)-res.Known, "known", res.Known)
	return res, nil
}

// restorePreview is what a restore would bring in, stored nowhere: each
// account found, with what it holds, and how many the wallet has already.
func (w *Wallet) restorePreview(s *restoreScan, fp string, recs []pqAccount) (PQRestoreResult, error) {
	have, err := w.pqAccounts()
	if err != nil {
		return PQRestoreResult{}, err
	}
	res := PQRestoreResult{Fingerprint: fp, Accounts: []PQAccountView{}}
	balances := map[string]*big.Int{}
	for _, rec := range recs {
		if b, err := s.ec.BalanceAt(s.ctx, util.HexToAddress(rec.Address), nil); err == nil {
			balances[strings.ToLower(rec.Address)] = b
		}
		// One in the wallet shows under the name it has there
		known := slices.IndexFunc(have, func(a pqAccount) bool { return strings.EqualFold(a.Address, rec.Address) })
		if known >= 0 {
			res.Known++
			rec.Name = have[known].Name
		}
		v := w.pqView(rec, balances, nil)
		v.InWallet = known >= 0
		res.Accounts = append(res.Accounts, v)
	}
	return res, nil
}

// PQCancelPending cancels anything a restored account may have signed
// elsewhere (spec §18 step 5): an empty batch at its current nonce. New
// payments then wait until it's final.
func (w *Wallet) PQCancelPending(id, password string) (SentTx, error) {
	if err := w.requireOpen(); err != nil {
		return SentTx{}, err
	}
	w.pq.opMu.Lock()
	defer w.pq.opMu.Unlock()
	sc, done, err := w.pqOperation(pqSendTimeout)
	if err != nil {
		return SentTx{}, err
	}
	defer done()
	ctx := sc.ctx
	a, entry, err := w.pqReady(id)
	if err != nil {
		return SentTx{}, err
	}
	before := cloneAccount(*a)
	if a.Restore != RestoreCancel {
		return SentTx{}, ErrPQRestoreNotAsked
	}
	// One kept already, which the record couldn't note: waited on, and
	// none asked for again
	if err := w.restoreBlock(a); !errors.Is(err, ErrPQRestorePending) {
		if a.Restore != RestoreCancel {
			if err := w.pqCommit(id, before, *a); err != nil {
				return SentTx{}, err
			}
			return SentTx{}, ErrPQRestoreNotAsked
		}
		return SentTx{}, err
	}
	account := util.HexToAddress(a.Address)
	nonce, err := sc.accountNonce(account, nil)
	if err != nil {
		return SentTx{}, err
	}
	gasKey := util.HexToAddress(a.GasKey)
	gasBal, err := sc.ec.BalanceAt(ctx, gasKey, nil)
	if err != nil {
		return SentTx{}, err
	}
	b, err := w.build(sc, a, &entry, nonce, nil, gasBal, sc.deadlineIn(pq.DeadlinePinned), routeA(a))
	if err != nil {
		return SentTx{}, err
	}
	var sent SentTx
	if routeAPossible(a, gasBal, sc.price, b.g) {
		data, err := w.signAndCheck(sc, a, b, password)
		if err != nil {
			return SentTx{}, err
		}
		gasNonce, err := sc.ec.PendingNonceAt(ctx, gasKey)
		if err != nil {
			return SentTx{}, err
		}
		tx, err := w.submitA(sc, a, b, data, gasNonce, sc.price, true, password)
		switch {
		case errors.Is(err, ErrPQMayBeOut):
			// Kept and cut off as it went out: it may be out, and it's
			// what the account waits on, as though it went
			sent = SentTx{Nonce: nonce, Unsure: true}
		case err != nil:
			return SentTx{}, err
		default:
			sent = SentTx{Hash: tx.Hash().Hex(), Nonce: nonce}
		}
	} else {
		v, err := w.sendB(sc, a, &entry, nonce, nil, gasBal, password, 0, true, queued{})
		if err != nil {
			return SentTx{}, err
		}
		sent = SentTx{Hash: v.TxHash, Nonce: nonce, Unsure: v.TxHash == ""}
	}
	a.Restore, a.RestoreNonce = RestoreWaiting, nonce
	if err := w.pqCommit(id, before, *a); err != nil {
		// The cancel is kept, and may be out: the account's record is
		// brought up to date from it (restoreBlock), by the engine or the
		// next payment, rather than a second cancel asked for
		logging.Warn("Failed to note a restored quantum-safe account's cancel: it's followed from the intent kept", "nonce", nonce, "err", err)
	}
	logging.Info("Cancelled anything pending for a restored quantum-safe account", "nonce", nonce)
	return sent, nil
}

// restoreBlock is why a restored account can't send yet, nil when it can.
// Its cancel's wait ends once that nonce is final. a is the caller's copy
// (pqReady), which it commits; the caller doesn't hold w.pq.mu.
func (w *Wallet) restoreBlock(a *pqAccount) error {
	if a.Restore == RestoreCancel {
		// Its cancel kept (PQCancelPending), which the record couldn't note
		// as the wallet locked when it went out: waited on as though noted
		intents, err := w.intentsOf(a.Address)
		if err != nil {
			return err
		}
		nonce, ok := keptRestoreCancel(intents, a.RestoreNonce)
		if !ok {
			return ErrPQRestorePending
		}
		a.Restore, a.RestoreNonce = RestoreWaiting, nonce
	}
	switch a.Restore {
	case RestoreWaiting:
		intents, err := w.intentsOf(a.Address)
		if err != nil {
			return err
		}
		if i := openRecord(intents, a.Address, a.RestoreNonce); i >= 0 {
			if intents[i].State == IntentFinal {
				a.Restore = ""
				return nil
			}
			return ErrPQRestoreWaiting
		}
		if slices.ContainsFunc(intents, func(r intentRecord) bool { return r.Nonce == a.RestoreNonce && r.State == IntentExpired }) {
			// Never in a block: cancelled again, at the nonce as it is then
			// (a record of its own beside the expired one)
			a.Restore = RestoreCancel
			return ErrPQRestorePending
		}
		return ErrPQRestoreWaiting
	}
	return nil
}

// keptRestoreCancel is the nonce of the newest cancel kept for a restored
// account that's waiting to cancel (RestoreCancel), not expired nor only
// refused: a record of cancels alone, as PQCancelPending makes (a
// payment's cancel shares its record with the payment), and nothing else
// is signed for the account until its cancel is final. Only one at or past
// from counts: the account's nonce as the restore found it
// (pqAccount.RestoreNonce while RestoreCancel), which a cancel signed for
// it takes or follows; one below is from before, an earlier restore's of
// the account removed since (R49), and cancels nothing signed elsewhere
// since then. A cancel of this restore's that's final already counts, so
// none is asked for again.
func keptRestoreCancel(intents []intentRecord, from uint64) (uint64, bool) {
	var nonce uint64
	found := false
	for _, r := range intents {
		live := slices.DeleteFunc(slices.Clone(r.Variants), func(v intentVariant) bool { return v.Refused })
		if r.Nonce < from || r.State == IntentExpired || len(live) == 0 || slices.ContainsFunc(live, func(v intentVariant) bool { return !v.Cancel }) {
			continue
		}
		if !found || r.Nonce > nonce {
			nonce, found = r.Nonce, true
		}
	}
	return nonce, found
}

// DevForgetPQ drops every quantum-safe account and intent the wallet
// keeps, its phrases left: the wallet as a second computer with the same
// phrase starts out, for the end-to-end tests of restore. Development
// builds only.
func (w *Wallet) DevForgetPQ() error {
	if !DevBuild() {
		return errors.New("development builds only")
	}
	if err := w.requireOpen(); err != nil {
		return err
	}
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return err
	}
	store.Accounts = nil
	if err := w.savePQLocked(store); err != nil {
		return err
	}
	return w.saveIntentsLocked(nil)
}
