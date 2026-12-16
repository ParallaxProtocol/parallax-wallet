// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"encoding/hex"
	"errors"
	"math/big"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax-wallet/backend/internal/pqfault"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
)

// madeAccount is a wallet with the funder's key and its phrase's first
// quantum-safe account, made, not activated.
func madeAccount(t *testing.T) (*Wallet, *berlintest.Node, WalletAccount, PQAccountView) {
	t.Helper()
	if testing.Short() {
		t.Skip("makes and checks SLH-DSA keys")
	}
	w, n := pqWallet(t)
	acc, err := w.ImportPrivateKey("", hex.EncodeToString(crypto.FromECDSA(pqFunder)), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	w.pq.mu.Lock()
	w.keyMu.Lock()
	seedID, err := w.storeOwnerSeed(ownerPhrase, "", testPassword, true)
	w.keyMu.Unlock()
	w.pq.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	view, err := w.PQCreate(PQCreateRequest{SeedID: seedID}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	return w, n, acc, view
}

// activating is madeAccount's account just activated from the funder,
// its two transactions in the pool.
func activating(t *testing.T) (*Wallet, *berlintest.Node, WalletAccount, PQAccountView, PQActivateResult) {
	t.Helper()
	w, n, acc, view := madeAccount(t)
	sent, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if sent.ReserveUnfunded {
		t.Fatal("the fee reserve wasn't funded")
	}
	return w, n, acc, view, sent
}

// pqRecord is the wallet's one quantum-safe account's record.
func pqRecord(t *testing.T, w *Wallet) pqAccount {
	t.Helper()
	recs, err := w.pqAccounts()
	if err != nil || len(recs) != 1 {
		t.Fatalf("records %+v, %v", recs, err)
	}
	return recs[0]
}

// refreshFinal mines past the confirmations set and runs the engine.
func refreshFinal(t *testing.T, w *Wallet, n *berlintest.Node) {
	t.Helper()
	n.MineEmpty(int(w.finalDepth()))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
}

// TestPQActivationSpedUp: an activation sped up from Activity is followed
// to its replacement, and the account is activated once that's final.
func TestPQActivationSpedUp(t *testing.T) {
	w, n, acc, view, sent := activating(t)
	if a := pqRecord(t, w); a.State != PQDeploying || a.DeployTx != sent.Hash || !strings.EqualFold(a.DeployFrom, acc.Address) ||
		a.DeployNonce != sent.Nonce || len(a.DeployRaw) == 0 {
		t.Fatalf("activating: %+v", a)
	}
	// Activated twice, or quoted, while on its way: said so, by its code
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword); !errors.Is(err, ErrPQDeploying) {
		t.Fatalf("activated twice: %v", err)
	}
	if _, err := w.PQActivationQuote(view.ID, acc.Address, lax(2, 100).String()); !errors.Is(err, ErrPQDeploying) || ErrorCode(err) != "pq.err.deploying" {
		t.Fatalf("quoted while activating: %v", err)
	}
	q, err := w.QuoteReplace(acc.Address, sent.Hash, ReplaceSpeedUp)
	if err != nil {
		t.Fatal(err)
	}
	faster, err := w.Replace(ReplaceRequest{From: acc.Address, Hash: sent.Hash, Kind: ReplaceSpeedUp, GasPriceWei: q.GasPriceWei, Password: testPassword})
	if err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.DeployTx != faster.Hash || a.State != PQDeploying {
		t.Fatalf("after the speed-up: %+v", a)
	}
	rs := minePool(t, n)
	if len(rs) != 2 || rs[0].TxHash.Hex() != faster.Hash {
		t.Fatalf("mined %d", len(rs))
	}
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.State != PQDeployed || a.DeployTx != "" || a.DeployRaw != nil || a.Restore != "" {
		t.Fatalf("after the speed-up is final: %+v", a)
	}
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword); !errors.Is(err, ErrPQAlreadyActive) {
		t.Fatalf("activated once active: %v", err)
	}
}

// TestPQActivationReplacedElsewhere: an activation replaced by another
// wallet holding the paying key, which the wallet never heard of, is
// found by the factory's event and followed as its own.
func TestPQActivationReplacedElsewhere(t *testing.T) {
	w, n, _, _, sent := activating(t)
	old := n.Prl.TxPool().Get(util.HexToHash(sent.Hash))
	if old == nil {
		t.Fatal("the activation isn't in the pool")
	}
	again, err := types.SignTx(types.NewTransaction(old.Nonce(), *old.To(), old.Value(), old.Gas(), new(big.Int).Mul(old.GasPrice(), big.NewInt(2)), old.Data()),
		types.LatestSignerForChainID(big.NewInt(2110)), pqFunder)
	if err != nil {
		t.Fatal(err)
	}
	if err := n.Prl.TxPool().AddLocal(again); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQDeploying || a.DeployTx != again.Hash().Hex() {
		t.Fatalf("after its replacement elsewhere: %+v", a)
	}
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.State != PQDeployed || a.Restore != "" {
		t.Fatalf("after its replacement is final: %+v", a)
	}
}

// TestPQActivationCancelled: an activation cancelled from Activity isn't
// sent again, and once the cancel is in a block, the account can be
// activated again.
func TestPQActivationCancelled(t *testing.T) {
	w, n, acc, view, sent := activating(t)
	q, err := w.QuoteReplace(acc.Address, sent.Hash, ReplaceCancel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Replace(ReplaceRequest{From: acc.Address, Hash: sent.Hash, Kind: ReplaceCancel, GasPriceWei: q.GasPriceWei, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQDeploying || a.DeployRaw != nil {
		t.Fatalf("after the cancel: %+v", a)
	}
	// Waiting: nothing sent again over the cancel
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	// In a block, not yet final (L-k): a shallow reorganisation could
	// still bring the activation back. Its confirmations one short of
	// those set, still waiting (R40); at them, it can be activated again
	if a := pqRecord(t, w); a.State != PQDeploying {
		t.Fatalf("after the cancel is in a block: %+v", a)
	}
	n.MineEmpty(int(w.finalDepth()) - 2)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQDeploying {
		t.Fatalf("one confirmation short of final: %+v", a)
	}
	n.MineEmpty(1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQCreated || a.DeployTx != "" || a.DeployFrom != "" || a.DeployRaw != nil || a.FloatTx != "" || a.FloatRaw != nil {
		t.Fatalf("after the cancel is final: %+v", a)
	}
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword); err != nil {
		t.Fatalf("activating again: %v", err)
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.State != PQDeployed {
		t.Fatalf("activated again: %+v", a)
	}
}

// TestPQActivationDropped: an activation gone from the pool (a restart:
// the node keeps no journal) is sent again; one that can't be, with
// nothing waiting at its nonce, lets the account be activated again.
func TestPQActivationDropped(t *testing.T) {
	w, n, acc, _ := madeAccount(t)
	a := pqRecord(t, w)
	entry := pqTestEntry(t)
	data, err := pq.PackFactory("deployAndFund", entry.Verifier, a.PQKey, util.HexToAddress(a.ECDSASigner), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	// Signed and recorded, as an activation is, and then gone with the pool
	tx := funderTx(t, n, pqFunder, &entry.Factory, lax(2, 100), 3_000_000, data)
	raw, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	err = w.updatePQ(func(s *pqStoreFile) error {
		r := &s.Accounts[0]
		r.State, r.DeployTx, r.DeployFrom, r.DeployNonce, r.DeployRaw = PQDeploying, tx.Hash().Hex(), acc.Address, tx.Nonce(), raw
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if n.Prl.TxPool().Get(tx.Hash()) == nil {
		t.Fatal("the activation wasn't sent again")
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.State != PQDeployed || a.Restore != "" {
		t.Fatalf("after it was sent again: %+v", a)
	}

	// A record of an activation that can't be sent again (a record from
	// before they were kept), gone from the pool: back to waiting for it
	err = w.updatePQ(func(s *pqStoreFile) error {
		r := &s.Accounts[0]
		r.State, r.DeployTx, r.DeployFrom, r.DeployRaw = PQDeploying, util.Hash{1}.Hex(), "", nil
		r.Address = util.Address{0xde, 0xad}.Hex() // no code there
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); a.State != PQCreated || a.DeployTx != "" {
		t.Fatalf("an activation gone for good: %+v", a)
	}
}

// TestPQActivationRefusals: nothing is sent to an account whose stored
// keys aren't what its phrase gives now, nor under a retired entry. Keys or
// an address that differ may be this computer's fault: signing stops
// until the wallet restarts (L-p).
func TestPQActivationRefusals(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	t.Cleanup(pqfault.Reset)
	good := pqRecord(t, w)
	for name, spoil := range map[string]func(a *pqAccount){
		"SLH-DSA key": func(a *pqAccount) { a.PQKey = slices.Clone(a.PQKey); a.PQKey[0] ^= 1 },
		"ECDSA leg":   func(a *pqAccount) { a.ECDSASigner = util.Address{0x1e}.Hex() },
		"gas key":     func(a *pqAccount) { a.GasKey = util.Address{0x9a}.Hex() },
		"address":     func(a *pqAccount) { a.Address = util.Address{0xad}.Hex() },
	} {
		if err := w.updatePQ(func(s *pqStoreFile) error { s.Accounts[0] = cloneAccount(good); spoil(&s.Accounts[0]); return nil }); err != nil {
			t.Fatal(err)
		}
		_, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword)
		// Said as the fault it may be, not as advice to remove the account
		if !errors.Is(err, ErrPQKeyMismatch) || !errors.Is(err, pq.ErrSigningFault) || ErrorCode(err) != "pq.err.signingFault" {
			t.Fatalf("%s not the phrase's: %v", name, err)
		}
		if len(n.Prl.TxPool().Pending(false)) != 0 {
			t.Fatalf("%s not the phrase's: something was sent", name)
		}
		if !pq.FaultLatched() {
			t.Fatalf("%s not the phrase's: signing goes on", name)
		}
		pqfault.Reset() // as a restart would
	}
	// Another factory in the record is the record's, not this computer's:
	// refused, with signing still on
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0] = cloneAccount(good)
		s.Accounts[0].Factory = util.Address{0xfa}.Hex()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.withSeed(good.SeedID, testPassword, func(seed []byte) error {
		k, err := derivePQKeys(seed, good.ChainID, pq.Own, good.Index, 0)
		if err != nil {
			return err
		}
		defer k.wipe()
		a := pqRecord(t, w)
		entry := pqTestEntry(t)
		return storedKeysMatch(&entry, &a, k)
	}); !errors.Is(err, ErrPQKeyMismatch) || ErrorCode(err) != "pq.err.keyMismatch" || pq.FaultLatched() {
		t.Fatalf("another factory: %v, latched %v", err, pq.FaultLatched())
	}
	if err := w.updatePQ(func(s *pqStoreFile) error { s.Accounts[0] = cloneAccount(good); return nil }); err != nil {
		t.Fatal(err)
	}

	retired := pqTestEntry(t)
	retired.Deprecated = pq.DeprecatedMoveFunds
	w.SetPQDeployments(&pq.DeploymentList{Version: 1, Entries: []pq.Deployment{retired}})
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword); !errors.Is(err, ErrPQDeprecated) {
		t.Fatalf("a retired entry: %v", err)
	}
	if _, err := w.PQActivationQuote(view.ID, acc.Address, lax(2, 100).String()); !errors.Is(err, ErrPQDeprecated) {
		t.Fatalf("quoted under a retired entry: %v", err)
	}
	if w.PQAvailable() || w.Info().PQAvailable {
		t.Fatal("available with only a retired entry")
	}
	if _, err := w.PQNewWords(); !errors.Is(err, ErrPQNoDeployment) {
		t.Fatalf("new words where no account can be made: %v", err)
	}
	w.SetPQDeployments(&pq.DeploymentList{Version: 1, Entries: []pq.Deployment{pqTestEntry(t)}})
	if !w.PQAvailable() || !w.Info().PQAvailable {
		t.Fatal("not available with its entry")
	}
}

// TestPQAvailableBeforeTheNodeStarts: with the node stopped, quantum-safe
// accounts are offered by the network it will start on, as its saved config
// says: the development chain has them in its genesis, mainnet in the
// shipped list.
func TestPQAvailableBeforeTheNodeStarts(t *testing.T) {
	t.Setenv("PARALLAX_DEV", "1")
	dir := t.TempDir()
	store, err := LoadConfigStore(filepath.Join(dir, "gui.json"))
	if err != nil {
		t.Fatal(err)
	}
	w, err := NewWallet(dir, NewNodeController(store))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.SetupPassword(testPassword); err != nil {
		t.Fatal(err)
	}
	if !w.PQAvailable() || w.pqChainID() != pq.MainnetChainID {
		t.Fatalf("not available on mainnet, whose entry ships: chain %d", w.pqChainID())
	}
	cfg := store.Get()
	cfg.DevChain = true
	if err := store.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if !w.PQAvailable() || w.pqChainID() != devNetworkID {
		t.Fatalf("not available on the development chain the stopped node will start: chain %d", w.pqChainID())
	}
	if _, err := w.PQNewWords(); err != nil {
		t.Fatalf("no phrase for the development chain the stopped node will start: %v", err)
	}
}

// TestPQIndexRules: the next account's number skips one whose ECDSA leg
// is a plain account of the phrase, and where the last 20 are unused, a
// removed one never activated is made again rather than none.
func TestPQIndexRules(t *testing.T) {
	w, _ := newTestWallet(t)
	store := pqStoreFile{}
	for i := range uint32(pqGap) {
		store.Removed = append(store.Removed, pqRemoved{SeedID: "seed-r", ChainID: 2110, Index: i})
	}
	if i, reused, err := w.nextPQIndex(&store, "seed-r", 2110); err != nil || !reused || i != 0 {
		t.Fatalf("20 removed unused: %d %v %v", i, reused, err)
	}
	store.Removed[19].Used = true
	if i, reused, err := w.nextPQIndex(&store, "seed-r", 2110); err != nil || reused || i != 20 {
		t.Fatalf("one used among them: %d %v %v", i, reused, err)
	}
	// Ledger Live's account 100 of the phrase is account 0's leg on chain 2110
	leg, _ := schemePath(SchemeLedgerLive, 100)
	w.mu.Lock()
	w.meta.SeedOf[util.Address{0x11}.Hex()] = seedRef{Seed: "seed-l", Path: leg.String()}
	w.mu.Unlock()
	if i, _, err := w.nextPQIndex(&pqStoreFile{}, "seed-l", 2110); err != nil || i != 1 {
		t.Fatalf("leg held as a plain account: %d %v", i, err)
	}
	if i, _, err := w.nextPQIndex(&pqStoreFile{}, "seed-l", 9999); err != nil || i != 0 {
		t.Fatalf("on another chain, another leg: %d %v", i, err)
	}
}

// TestRemoveSeedForgetsRemoved: a phrase removed takes its removed
// quantum-safe accounts' numbers with it.
func TestRemoveSeedForgetsRemoved(t *testing.T) {
	w, _ := newTestWallet(t)
	w.pq.mu.Lock()
	w.keyMu.Lock()
	seedID, err := w.storeOwnerSeed(ownerPhrase, "", testPassword, true)
	w.keyMu.Unlock()
	w.pq.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	err = w.updatePQ(func(s *pqStoreFile) error {
		s.Removed = []pqRemoved{{SeedID: seedID, ChainID: 2110, Index: 0}, {SeedID: "other", ChainID: 2110, Index: 3}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.RemoveSeed(seedID, testPassword); err != nil {
		t.Fatal(err)
	}
	w.pq.mu.Lock()
	store, err := w.loadPQLocked()
	w.pq.mu.Unlock()
	if err != nil || len(store.Removed) != 1 || store.Removed[0].SeedID != "other" {
		t.Fatalf("removed after the phrase went: %+v, %v", store.Removed, err)
	}
}

// TestAssistantSelectedPQ: the assistant isn't told a quantum-safe
// account is selected, as it isn't listed to it.
func TestAssistantSelectedPQ(t *testing.T) {
	w, _ := pqWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	a := testPQAccount("seed-1", 0)
	if err := w.addPQAccount(a); err != nil {
		t.Fatal(err)
	}
	if err := w.Select(pqID(a)); err != nil {
		t.Fatal(err)
	}
	as := &Assistant{deps: AssistantDeps{Wallet: w}}
	out, err := as.walletAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if sel := out.(map[string]any)["selected"]; sel != "" {
		t.Fatalf("selected %v", sel)
	}
}

// twoVerifierChain is a wallet on a chain listing two entries with
// factories and verifiers of their own, the newer one last.
func twoVerifierChain(t *testing.T) (*Wallet, *berlintest.Node, []pq.Deployment) {
	t.Helper()
	if testing.Short() {
		t.Skip("derives and signs SLH-DSA keys")
	}
	w, _ := newTestWallet(t)
	_, fac := pqArtifact(t, "PQAccountFactory")
	_, ver := pqArtifact(t, "SlhDsaSha2_128sVerifier")
	verB := util.Address{0x5e, 0x20}
	n := berlintest.StartNode(t, 2110, validation.GenesisAlloc{
		crypto.PubkeyToAddress(pqFunder.PublicKey): {Balance: new(big.Int).Mul(pqLAX, big.NewInt(1000))},
		pqFactory:  {Balance: new(big.Int), Code: fac},
		pqFactoryB: {Balance: new(big.Int), Code: fac},
		pqVerif:    {Balance: new(big.Int), Code: ver},
		verB:       {Balance: new(big.Int), Code: ver},
	})
	idx, err := openHistoryIndex(t.TempDir(), n.Prl.BlockChain(), n.Prl.ChainDb())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(idx.Close)
	w.node = &NodeController{cfg: &ConfigStore{cfg: defaultGUIConfig(), path: filepath.Join(t.TempDir(), "gui.json")}, stack: n.Stack, parallax: n.Prl, history: idx}
	w.ready = func() error { return nil }
	a := pqTestEntry(t)
	b := a
	b.Factory, b.Verifier = pqFactoryB, verB
	w.SetPQDeployments(&pq.DeploymentList{Version: 1, Entries: []pq.Deployment{a, b}})
	indexChecks(w, idx)
	return w, n, []pq.Deployment{a, b}
}

// TestPQRestoreAdoptsAsActivation: an account the wallet made but didn't
// activate, found by Find accounts deployed under an older entry, is
// taken as an activation that finds it deployed takes it: at the
// deployed address, with that entry's verifier (so its entry is found),
// and anything signed elsewhere cancelled before it sends.
func TestPQRestoreAdoptsAsActivation(t *testing.T) {
	w, n, entries := twoVerifierChain(t)
	w.pq.mu.Lock()
	w.keyMu.Lock()
	seedID, err := w.storeOwnerSeed(ownerPhrase, "", testPassword, true)
	w.keyMu.Unlock()
	w.pq.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	view, err := w.PQCreate(PQCreateRequest{SeedID: seedID, Name: "Vault"}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if a := pqRecord(t, w); !strings.EqualFold(a.Factory, entries[1].Factory.Hex()) {
		t.Fatalf("made under %s", a.Factory)
	}
	k := keysOf(t, phraseSeed(ownerPhrase), pq.Own, 0, 0)
	older := deployAt(t, n, entries[0], k, lax(1, 10))
	if _, err := w.PQRestore(PQRestoreRequest{SeedID: seedID}, testPassword); err != nil {
		t.Fatal(err)
	}
	a := pqRecord(t, w)
	if a.State != PQDeployed || a.Address != older.Hex() || !strings.EqualFold(a.Factory, entries[0].Factory.Hex()) ||
		!strings.EqualFold(a.Verifier, entries[0].Verifier.Hex()) || a.Restore != RestoreCancel || a.Name != "Vault" || pqID(a) != view.ID {
		t.Fatalf("adopted: %+v", a)
	}
	if _, err := w.pqEntry(&a); err != nil {
		t.Fatalf("its entry: %v", err)
	}
	if _, err := w.PQSend(view.ID, bob.Hex(), "1", "", testPassword); !errors.Is(err, ErrPQRestorePending) {
		t.Fatalf("send before cancelling: %v", err)
	}
}

// TestPQImportKeepsLegs: a phrase whose restore (an import's dry run)
// found quantum-safe accounts keeps its Ledger Live account at their
// ECDSA leg's path out of the import, even used; so does one nothing has
// looked at yet (onboarding's import runs no dry run), where quantum-safe
// accounts can be made (L-n). One a restore found to own none lists it.
func TestPQImportKeepsLegs(t *testing.T) {
	w, n, entries := restoreChain(t)
	seed := phraseSeed(ownerPhrase)
	deployAt(t, n, entries[0], keysOf(t, seed, pq.Own, 0, 0), lax(1, 10))
	leg := keysOf(t, seed, pq.Own, 0, 0).LegAddress()
	fund(t, n, leg.Hex(), lax(1, 100)) // used as a plain account elsewhere
	scan := func() SeedCandidate {
		t.Helper()
		cs, err := w.ScanSeed(ownerPhrase, "", SchemeLedgerLive, 100, 1)
		if err != nil || len(cs) != 1 || cs[0].Address != leg.Hex() {
			t.Fatalf("scan %+v, %v (the leg %s)", cs, err, leg.Hex())
		}
		return cs[0]
	}
	if c := scan(); !c.Reserved {
		t.Fatal("a used leg path offered before anything looked for the phrase's quantum-safe accounts")
	}
	picks := []SeedPick{{Scheme: SchemeStandard, Index: 0}, {Scheme: SchemeLedgerLive, Index: 100}}
	if _, err := w.ImportSeed("", ownerPhrase, "", testPassword, picks); !errors.Is(err, ErrPQLegPath) {
		t.Fatalf("import picking the leg with no dry run: %v", err)
	}
	// A phrase a restore found to own none: its used one is listed
	other := devPhrase
	if _, err := w.PQRestore(PQRestoreRequest{Words: other, DryRun: true}, testPassword); !errors.Is(err, ErrPQNothingFound) {
		t.Fatalf("restore of a phrase with none: %v", err)
	}
	otherLeg, err := w.ScanSeed(other, "", SchemeLedgerLive, 100, 1)
	if err != nil || len(otherLeg) != 1 {
		t.Fatal(otherLeg, err)
	}
	fund(t, n, otherLeg[0].Address, lax(1, 100))
	if cs, err := w.ScanSeed(other, "", SchemeLedgerLive, 100, 1); err != nil || cs[0].Reserved || !cs[0].Used {
		t.Fatalf("a used leg path of a phrase that owns none: %+v, %v", cs, err)
	}

	if _, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase, DryRun: true}, testPassword); err != nil {
		t.Fatal(err)
	}
	if c := scan(); !c.Reserved {
		t.Fatal("the leg path isn't kept once the phrase owns quantum-safe accounts")
	}
	if _, err := w.ImportSeed("", ownerPhrase, "", testPassword, picks); !errors.Is(err, ErrPQLegPath) {
		t.Fatalf("import picking the leg: %v", err)
	}
}

// signedActivation is account a's activation signed by the funder at its
// next nonce and gas price, not sent, recorded as sent: an activation the
// pool lost.
func signedActivation(t *testing.T, w *Wallet, n *berlintest.Node, acc WalletAccount, price int64) *types.Transaction {
	t.Helper()
	a := pqRecord(t, w)
	entry := pqTestEntry(t)
	data, err := pq.PackFactory("deployAndFund", entry.Verifier, a.PQKey, util.HexToAddress(a.ECDSASigner), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	st, _ := n.BC.StateAt(n.Head().Root())
	tx, err := types.SignTx(types.NewTransaction(st.GetNonce(util.HexToAddress(acc.Address)), entry.Factory, lax(2, 100), 3_000_000, big.NewInt(price), data),
		types.LatestSignerForChainID(big.NewInt(2110)), pqFunder)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := tx.MarshalBinary()
	err = w.updatePQ(func(s *pqStoreFile) error {
		r := &s.Accounts[0]
		r.State, r.DeployTx, r.DeployFrom, r.DeployNonce, r.DeployRaw = PQDeploying, tx.Hash().Hex(), acc.Address, tx.Nonce(), raw
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

// TestPQActivationSentAgainLocked (H2 while locked): an activation the pool
// lost is sent again by the background signer while the wallet is locked,
// as the unlocked engine does: its signed transaction needs no key. Not
// once it's cancelled (Replace), the background view forgetting it at
// once, nor over another transaction of the paying account's waiting at
// its nonce.
func TestPQActivationSentAgainLocked(t *testing.T) {
	w, n, acc, _ := madeAccount(t)
	tx := signedActivation(t, w, n, acc, 5e9)
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	w.Lock()
	w.backgroundTick(context.Background())
	if n.Prl.TxPool().Get(tx.Hash()) == nil {
		t.Fatal("the activation wasn't sent again while locked")
	}

	// Cancelled: the background signer has nothing of it to send again
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	q, err := w.QuoteReplace(acc.Address, tx.Hash().Hex(), ReplaceCancel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Replace(ReplaceRequest{From: acc.Address, Hash: tx.Hash().Hex(), Kind: ReplaceCancel, GasPriceWei: q.GasPriceWei, Password: testPassword}); err != nil {
		t.Fatal(err)
	}
	w.bg.mu.Lock()
	left := len(w.bg.deploys)
	w.bg.mu.Unlock()
	if left != 0 {
		t.Fatal("a cancelled activation is still sent again while locked")
	}
	minePool(t, n)
	refreshFinal(t, w, n)
	if a := pqRecord(t, w); a.State != PQCreated {
		t.Fatalf("after the cancel: %+v", a)
	}

	// A speed-up is what's sent again from then on
	w.noteDeployReplaced(util.HexToAddress(acc.Address), 7, []byte{1})
	w.noteDeployReplaced(util.HexToAddress(acc.Address), 7, []byte{2})
	w.bg.mu.Lock()
	got := slices.Clone(w.bg.deploys)
	w.bg.deploys = nil
	w.bg.mu.Unlock()
	if len(got) != 1 || got[0].raw[0] != 2 {
		t.Fatalf("after a speed-up: %+v", got)
	}

	// Another payment of the paying account's waits at its nonce: not
	// pushed out, though the activation pays more
	tx = signedActivation(t, w, n, acc, 5e9)
	other, err := types.SignTx(types.NewTransaction(tx.Nonce(), bob, lax(1, 100), 21_000, big.NewInt(1e9), nil), types.LatestSignerForChainID(big.NewInt(2110)), pqFunder)
	if err != nil {
		t.Fatal(err)
	}
	if errs := n.Prl.TxPool().AddLocals([]*types.Transaction{other}); errs[0] != nil {
		t.Fatal(errs[0])
	}
	if err := w.refreshBackground(); err != nil {
		t.Fatal(err)
	}
	w.Lock()
	w.backgroundTick(context.Background())
	if n.Prl.TxPool().Get(tx.Hash()) != nil || n.Prl.TxPool().Get(other.Hash()) == nil {
		t.Fatal("the activation pushed out another payment waiting at its nonce")
	}
}

// TestPQActivationReviewedTotal (M15): an activation takes at most the
// total its review showed: dearer, it's refused with the coded
// ErrPQPriceChanged and nothing is sent; at that total it goes out.
func TestPQActivationReviewedTotal(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	amount := lax(2, 100).String()
	q, err := w.PQActivationQuote(view.ID, acc.Address, amount)
	if err != nil {
		t.Fatal(err)
	}
	total, _ := new(big.Int).SetString(q.TotalWei, 10)
	less := new(big.Int).Sub(total, big.NewInt(1)).String()
	_, err = w.PQActivateFrom(view.ID, acc.Address, amount, less, testPassword)
	if !errors.Is(err, ErrPQPriceChanged) || ErrorCode(err) != "pq.err.priceChanged" {
		t.Fatalf("dearer than reviewed: %v", err)
	}
	if len(poolTxs(n)) != 0 || pqRecord(t, w).State != PQCreated {
		t.Fatal("something was sent for an activation dearer than reviewed")
	}
	if _, err := w.PQActivateFrom(view.ID, acc.Address, amount, "not wei", testPassword); !errors.Is(err, ErrBadAmount) {
		t.Fatalf("an unreadable bound: %v", err)
	}
	if _, err := w.PQActivateFrom(view.ID, acc.Address, amount, q.TotalWei, testPassword); err != nil {
		t.Fatalf("at the reviewed total: %v", err)
	}
	// What left the paying account's balance is at most what was reviewed
	var out big.Int
	for _, tx := range poolTxs(n) {
		out.Add(&out, tx.Value())
		out.Add(&out, new(big.Int).Mul(tx.GasPrice(), new(big.Int).SetUint64(tx.Gas())))
	}
	if out.Cmp(total) > 0 {
		t.Fatalf("the activation may take %s, above the reviewed %s", &out, total)
	}
}

// TestPQActivationHoldsNoStoreLock (M8): an activation holds the store's
// lock only to read and write its record: waiting on the keys (keyMu, as
// another signing holds them) or the node, the account list, a rename
// and the wallet's info don't wait for it, and what was renamed meanwhile
// survives its write-back.
func TestPQActivationHoldsNoStoreLock(t *testing.T) {
	w, n, acc, view := madeAccount(t)
	w.keyMu.Lock()
	result := make(chan error, 1)
	go func() {
		_, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword)
		result <- err
	}()
	// Under way: it holds the operations' lock, and waits for keyMu
	deadline := time.Now().Add(time.Minute)
	for w.pq.opMu.TryLock() {
		w.pq.opMu.Unlock()
		if time.Now().After(deadline) {
			w.keyMu.Unlock()
			t.Fatal("the activation never got under way")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond)
	returnsWithin(t, 2*time.Second, "the readers during an activation", func() {
		if _, err := w.pqAccounts(); err != nil {
			t.Error(err)
		}
		if _, err := w.PQActivationNeeded(view.ID); err != nil {
			t.Error(err)
		}
		if err := w.renamePQ(view.ID, "Renamed"); err != nil {
			t.Error(err)
		}
	})
	w.keyMu.Unlock()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Minute):
		t.Fatal("the activation didn't finish")
	}
	if a := pqRecord(t, w); a.State != PQDeploying || a.Name != "Renamed" {
		t.Fatalf("after the activation: %q, %q", a.State, a.Name)
	}
	if len(poolTxs(n)) == 0 {
		t.Fatal("nothing sent")
	}
}
