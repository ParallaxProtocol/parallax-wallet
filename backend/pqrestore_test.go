// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"fmt"
	"math/big"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
	"github.com/tyler-smith/go-bip39"
)

// A second factory, newer in the list than pqFactory: the same contracts
// at another address, so the same keys predict another account.
var pqFactoryB = util.Address{0xfa, 0xc8}

// restoreChain is a wallet on a chain listing two deployment entries.
func restoreChain(t *testing.T) (*Wallet, *berlintest.Node, []pq.Deployment) {
	t.Helper()
	if testing.Short() {
		t.Skip("derives and signs SLH-DSA keys")
	}
	w, _ := newTestWallet(t)
	_, fac := pqArtifact(t, "PQAccountFactory")
	_, ver := pqArtifact(t, "SlhDsaSha2_128sVerifier")
	n := berlintest.StartNode(t, 2110, validation.GenesisAlloc{
		crypto.PubkeyToAddress(pqFunder.PublicKey): {Balance: new(big.Int).Mul(pqLAX, big.NewInt(1000))},
		pqFactory:  {Balance: new(big.Int), Code: fac},
		pqFactoryB: {Balance: new(big.Int), Code: fac},
		pqVerif:    {Balance: new(big.Int), Code: ver},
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
	b.Factory = pqFactoryB
	w.SetPQDeployments(&pq.DeploymentList{Version: 1, Entries: []pq.Deployment{a, b}})
	indexChecks(w, idx)
	return w, n, []pq.Deployment{a, b}
}

func phraseSeed(phrase string) []byte { return bip39.NewSeed(phrase, "") }

// keysOf are an account's keys from a phrase.
func keysOf(t *testing.T, seed []byte, b pq.Branch, i, g uint32) *pqKeys {
	t.Helper()
	k, err := derivePQKeys(seed, 2110, b, i, g)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(k.wipe)
	return k
}

// deployAt deploys the account of keys under entry, funded with value,
// from the funder, as anyone may.
func deployAt(t *testing.T, n *berlintest.Node, e pq.Deployment, k *pqKeys, value *big.Int) util.Address {
	t.Helper()
	addr, err := e.Predict(k.PQKey(), k.LegAddress(), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	data, err := pq.PackFactory("deployAndFund", e.Verifier, k.PQKey(), k.LegAddress(), big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	if _, rs := n.Mine(funderTx(t, n, pqFunder, &e.Factory, value, 3_000_000, data)); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("deployAndFund failed")
	}
	return addr
}

// rotateTo moves a deployed account at nonce from keys cur to keys next
// of generation g, in an intent its current keys sign and the funder
// submits.
func rotateTo(t *testing.T, n *berlintest.Node, e pq.Deployment, account util.Address, nonce uint64, cur, next *pqKeys, g uint32) {
	t.Helper()
	chain := big.NewInt(2110)
	rot := &pq.Rotation{Nonce: new(big.Int).SetUint64(nonce), Verifier: e.Verifier, PQKey: next.PQKey(), ECDSASigner: next.LegAddress(), KeyGeneration: big.NewInt(int64(g))}
	d := rot.Digest(chain, account)
	newPQ, err := next.SLH.Sign(d, nil)
	if err != nil {
		t.Fatal(err)
	}
	newEC, err := pq.SignECDSA(next.Leg, d)
	if err != nil {
		t.Fatal(err)
	}
	data, err := pq.PackRotate(rot, newPQ, newEC)
	if err != nil {
		t.Fatal(err)
	}
	calls := []pq.Call{{Target: account, Value: new(big.Int), Data: data}}
	in := &pq.Intent{
		Calls: calls, Nonce: new(big.Int).SetUint64(nonce), Deadline: big.NewInt(time.Now().Add(time.Hour).Unix()),
		CallsGas: new(big.Int).SetUint64(pq.RotateGas(e.VerifyGasBound) + 100_000), BaseGas: new(big.Int),
		MaxGasPrice: big.NewInt(2e9), MaxRefund: new(big.Int), RelayerFee: new(big.Int),
	}
	l, err := pq.ExecuteCalldataLen(in, true)
	if err != nil {
		t.Fatal(err)
	}
	in.BaseGas.SetUint64(pq.BaseGas(l, pq.PayeeOrigin))
	gas, err := pq.TotalGas(in.CallsGas.Uint64(), e.VerifyGasBound, in.BaseGas.Uint64(), 0, calls)
	if err != nil {
		t.Fatal(err)
	}
	if in.MaxRefund, err = pq.MaxRefund(in.MaxGasPrice, gas, nil); err != nil {
		t.Fatal(err)
	}
	pqSig, ecSig, err := cur.SignIntent(in, chain, account)
	if err != nil {
		t.Fatal(err)
	}
	exec, err := pq.PackExecute(in, pqSig, ecSig)
	if err != nil {
		t.Fatal(err)
	}
	_, rs := n.Mine(funderTx(t, n, pqFunder, &account, new(big.Int), gas, exec))
	if found, ok := executedIn(rs[0]); rs[0].Status != types.ReceiptStatusSuccessful || !found || !ok {
		t.Fatal("the rotation didn't run")
	}
}

// TestPQRestore: a phrase typed back finds every account it made, across
// two deployment entries whose gaps are each past 20 but not together;
// a rotated account at its generation; an undeployed one by its gas
// key, and one by a token sent to its address; one whose keys were
// changed to another phrase's, watch-only; and a received account through
// its Rotated event. Restoring again adds nothing (§18).
func TestPQRestore(t *testing.T) {
	w, n, entries := restoreChain(t)
	a, b := entries[0], entries[1]
	seed := phraseSeed(ownerPhrase)
	other := phraseSeed(strings.Repeat("zoo ", 23) + "vote")

	acc0 := deployAt(t, n, a, keysOf(t, seed, pq.Own, 0, 0), lax(1, 1))
	acc18 := deployAt(t, n, b, keysOf(t, seed, pq.Own, 18, 0), lax(1, 1))
	acc36 := deployAt(t, n, a, keysOf(t, seed, pq.Own, 36, 0), lax(1, 1))
	rotateTo(t, n, a, acc36, 0, keysOf(t, seed, pq.Own, 36, 0), keysOf(t, seed, pq.Own, 36, 1), 1)

	// Account 40: never deployed, its gas key funded
	fund(t, n, crypto.PubkeyToAddress(keysOf(t, seed, pq.Own, 40, 0).Gas.PublicKey).Hex(), lax(1, 2))

	// Account 45: never deployed, a token sent to its address under the newer entry
	k45 := keysOf(t, seed, pq.Own, 45, 0)
	addr45, _ := b.Predict(k45.PQKey(), k45.LegAddress(), big.NewInt(0))
	token := deployCode(t, n, tokenCode())
	if _, rs := n.Mine(funderTx(t, n, pqFunder, &token, new(big.Int), 100_000, transferData(addr45, 5))); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("the token transfer failed")
	}

	// Account 50: its keys changed to another phrase's
	acc50 := deployAt(t, n, a, keysOf(t, seed, pq.Own, 50, 0), lax(1, 1))
	rotateTo(t, n, a, acc50, 0, keysOf(t, seed, pq.Own, 50, 0), keysOf(t, other, pq.Own, 0, 0), 0)

	// Received account 0: another phrase's account, rotated to this phrase's received keys
	given := deployAt(t, n, a, keysOf(t, other, pq.Own, 3, 0), lax(1, 1))
	rotateTo(t, n, a, given, 0, keysOf(t, other, pq.Own, 3, 0), keysOf(t, seed, pq.Received, 0, 0), 0)

	// A look first, as a phrase import shows it: the same accounts, nothing stored
	seedsBefore := len(w.Info().Seeds)
	preview, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase, DryRun: true}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if stored, _ := w.pqAccounts(); len(stored) != 0 || len(w.Info().Seeds) != seedsBefore {
		t.Fatalf("a dry run stored %d accounts, phrases %d → %d", len(stored), seedsBefore, len(w.Info().Seeds))
	}

	// Named as the app names new accounts, in the order found; one past the names, unnamed
	names := make([]string, len(preview.Accounts)-1)
	for i := range names {
		names[i] = fmt.Sprintf("Account %d", i+2)
	}
	res, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase, Names: names}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range res.Accounts {
		if want := append(names, "")[i]; a.Name != want {
			t.Fatalf("account %d named %q, want %q", i, a.Name, want)
		}
	}
	if len(preview.Accounts) != len(res.Accounts) || preview.Fingerprint != res.Fingerprint {
		t.Fatalf("the dry run found %d accounts (%s), the restore %d (%s)",
			len(preview.Accounts), preview.Fingerprint, len(res.Accounts), res.Fingerprint)
	}
	for i := range preview.Accounts {
		if !strings.EqualFold(preview.Accounts[i].Address, res.Accounts[i].Address) {
			t.Fatalf("account %d: dry run %s, restore %s", i, preview.Accounts[i].Address, res.Accounts[i].Address)
		}
	}
	for _, a := range preview.Accounts {
		if a.InWallet {
			t.Fatalf("before the restore, the dry run has %s in the wallet", a.Address)
		}
	}
	// Looked at again, they're all in the wallet, under the names they took there
	again, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase, DryRun: true}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	for i, a := range again.Accounts {
		if !a.InWallet || a.Name != res.Accounts[i].Name {
			t.Fatalf("after the restore, the dry run's account %d: %+v", i, a)
		}
	}
	if again.Known != len(again.Accounts) {
		t.Fatalf("after the restore, %d of %d known", again.Known, len(again.Accounts))
	}
	if want, _ := restoreFingerprint(seed); res.Fingerprint != want || len(res.Fingerprint) != 8 {
		t.Fatalf("fingerprint %q, want %q", res.Fingerprint, want)
	}
	recs, err := w.pqAccounts()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]pqAccount{}
	for _, r := range recs {
		got[fmt.Sprintf("%d/%02d", r.Branch, r.Index)] = r
	}
	check := func(key string, want func(pqAccount) bool, what string) {
		t.Helper()
		r, ok := got[key]
		if !ok {
			t.Errorf("%s: not found", key)
			return
		}
		if !want(r) {
			t.Errorf("%s: %s: %+v", key, what, r)
		}
	}
	own := "0/"
	check(own+"00", func(r pqAccount) bool {
		return r.State == PQDeployed && r.Address == acc0.Hex() && r.Factory == a.Factory.Hex() && r.Restore == RestoreCancel
	}, "deployed under the first entry")
	check(own+"18", func(r pqAccount) bool {
		return r.State == PQDeployed && r.Address == acc18.Hex() && r.Factory == b.Factory.Hex()
	}, "deployed under the newer entry")
	check(own+"36", func(r pqAccount) bool { return r.State == PQDeployed && r.Address == acc36.Hex() && r.Generation == 1 }, "rotated to generation 1")
	check(own+"40", func(r pqAccount) bool {
		return r.State == PQCreated && r.GasKey == crypto.PubkeyToAddress(keysOf(t, seed, pq.Own, 40, 0).Gas.PublicKey).Hex()
	}, "by its gas key")
	check(own+"45", func(r pqAccount) bool {
		return r.State == PQCreated && r.Address == addr45.Hex() && r.Factory == b.Factory.Hex()
	}, "under the entry its token went to")
	check(own+"50", func(r pqAccount) bool { return r.State == PQWatch && r.Address == acc50.Hex() && r.Restore == "" }, "watch-only")
	check("1/00", func(r pqAccount) bool { return r.State == PQDeployed && r.Address == given.Hex() }, "received")
	if len(recs) != 7 || len(res.Accounts) != 7 || res.Known != 0 {
		t.Fatalf("%d accounts kept, %d reported (%d known): %+v", len(recs), len(res.Accounts), res.Known, recs)
	}
	// The phrase was kept, once
	if id, _ := w.seedIDOf(ownerPhrase, ""); id == "" || recs[0].SeedID != id {
		t.Fatal("the phrase wasn't kept for its accounts")
	}

	// Again, from the phrase now in the wallet: nothing new
	res, err = w.PQRestore(PQRestoreRequest{SeedID: recs[0].SeedID}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := w.pqAccounts(); len(again) != 7 || res.Known != 7 {
		t.Fatalf("restoring again: %d accounts, %d known", len(again), res.Known)
	}
	// A new account takes the next index after the restored ones
	if view, err := w.PQCreate(PQCreateRequest{SeedID: recs[0].SeedID, Name: "Next"}, testPassword); err != nil || view.Index != 51 {
		t.Fatalf("next account: %+v, %v", view, err)
	}
}

// TestPQRestoreNothing: a phrase that made nothing finds nothing, and
// isn't kept.
func TestPQRestoreNothing(t *testing.T) {
	w, _, _ := restoreChain(t)
	if _, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase}, testPassword); !errors.Is(err, ErrPQNothingFound) {
		t.Fatalf("got %v", err)
	}
	if id, _ := w.seedIDOf(ownerPhrase, ""); id != "" {
		t.Fatal("a phrase that made nothing was kept")
	}
	if _, err := w.PQRestore(PQRestoreRequest{Words: "not a phrase"}, testPassword); !errors.Is(err, ErrBadMnemonic) {
		t.Fatalf("bad words: %v", err)
	}
}

// TestPQRestoreCancelsFirst: a restored account sends nothing until it has
// cancelled anything pending and that cancel is 12 deep (§18).
func TestPQRestoreCancelsFirst(t *testing.T) {
	w, n, entries := restoreChain(t)
	seed := phraseSeed(ownerPhrase)
	k := keysOf(t, seed, pq.Own, 0, 0)
	acc := deployAt(t, n, entries[0], k, lax(3, 1))
	fund(t, n, crypto.PubkeyToAddress(k.Gas.PublicKey).Hex(), lax(1, 10)) // the fee reserve, as the old computer left it
	res, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Accounts[0].ID
	if res.Accounts[0].Restore != RestoreCancel || res.Accounts[0].Address != acc.Hex() {
		t.Fatalf("%+v", res.Accounts[0])
	}
	if _, err := w.PQSend(id, bob.Hex(), "1", "", testPassword); !errors.Is(err, ErrPQRestorePending) {
		t.Fatalf("send before the cancel: %v", err)
	}
	sent, err := w.PQCancelPending(id, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if sent.Nonce != 0 {
		t.Fatalf("cancelled at nonce %d", sent.Nonce)
	}
	if _, err := w.PQCancelPending(id, testPassword); !errors.Is(err, ErrPQRestoreNotAsked) {
		t.Fatalf("cancelled twice: %v", err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQSend(id, bob.Hex(), "1", "", testPassword); !errors.Is(err, ErrPQRestoreWaiting) {
		t.Fatalf("send before the cancel is final: %v", err)
	}
	n.MineEmpty(12)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if recs, _ := w.pqAccounts(); recs[0].Restore != "" {
		t.Fatalf("still restoring: %q", recs[0].Restore)
	}
	if _, err := w.PQSend(id, bob.Hex(), "1", "", testPassword); err != nil {
		t.Fatalf("send after the cancel is final: %v", err)
	}
	intents, _ := w.intentsOf(acc.Hex())
	if !slices.ContainsFunc(intents, func(r intentRecord) bool { return r.Nonce == 0 && r.Variants[0].Cancel }) {
		t.Fatal("no cancel recorded at nonce 0")
	}
}

// acceptAll is the runtime of a verifier that accepts any signature: its
// validKey(bytes) is true for any key, and verify() returns ERC-7913's
// magic for anything.
func acceptAll() []byte {
	sel := crypto.Keccak256([]byte("validKey(bytes)"))[:4]
	code := []byte{0x60, 0x00, 0x35, 0x60, 0xe0, 0x1c} // selector
	code = append(code, 0x63)
	code = append(code, sel...)
	code = append(code, 0x14, 0x60, 0x1f, 0x57)                                                                         // validKey(bytes): jump
	code = append(code, 0x63, 0x02, 0x4a, 0xd3, 0x18, 0x60, 0xe0, 0x1b, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xf3) // the magic
	code = append(code, 0x5b, 0x60, 0x01, 0x60, 0x00, 0x52, 0x60, 0x20, 0x60, 0x00, 0xf3)                               // true
	return code
}

// spoofRotated makes an account with genuine code, through the listed
// factory with the verifier evil, rotate to pqKey, someone else's, with
// no ECDSA leg: a Rotated event naming that key, which anyone can emit.
func spoofRotated(t *testing.T, n *berlintest.Node, e pq.Deployment, evil util.Address, attacker *pqKeys, pqKey []byte) util.Address {
	t.Helper()
	e.Verifier = evil
	account := deployAt(t, n, e, attacker, lax(1, 1))
	chain := big.NewInt(2110)
	rot := &pq.Rotation{Nonce: new(big.Int), Verifier: evil, PQKey: pqKey, KeyGeneration: new(big.Int)}
	data, err := pq.PackRotate(rot, []byte{1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	calls := []pq.Call{{Target: account, Value: new(big.Int), Data: data}}
	in := &pq.Intent{
		Calls: calls, Nonce: new(big.Int), Deadline: big.NewInt(time.Now().Add(time.Hour).Unix()),
		CallsGas: big.NewInt(500_000), BaseGas: big.NewInt(100_000),
		MaxGasPrice: big.NewInt(2e9), MaxRefund: new(big.Int), RelayerFee: new(big.Int),
	}
	_, ecSig, err := attacker.SignIntent(in, chain, account)
	if err != nil {
		t.Fatal(err)
	}
	exec, err := pq.PackExecute(in, []byte{1}, ecSig)
	if err != nil {
		t.Fatal(err)
	}
	_, rs := n.Mine(funderTx(t, n, pqFunder, &account, new(big.Int), 2_000_000, exec))
	if found, ok := executedIn(rs[0]); rs[0].Status != types.ReceiptStatusSuccessful || !found || !ok {
		t.Fatal("the spoofed rotation didn't run")
	}
	return account
}

// TestPQRestoreIgnoresSpoofedRotated: a Rotated event naming the phrase's
// received key, emitted first by a genuine-code account through a
// verifier that accepts anything and with no ECDSA leg, doesn't take the
// received account's place: restore finds the one its leg signed into.
func TestPQRestoreIgnoresSpoofedRotated(t *testing.T) {
	w, n, entries := restoreChain(t)
	a := entries[0]
	seed := phraseSeed(ownerPhrase)
	other := phraseSeed(strings.Repeat("zoo ", 23) + "vote")
	received := keysOf(t, seed, pq.Received, 0, 0)

	evil := deployCode(t, n, acceptAll())
	spoof := spoofRotated(t, n, a, evil, keysOf(t, other, pq.Own, 9, 0), received.PQKey())
	given := deployAt(t, n, a, keysOf(t, other, pq.Own, 3, 0), lax(1, 1))
	rotateTo(t, n, a, given, 0, keysOf(t, other, pq.Own, 3, 0), received, 0)

	res, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	recs, _ := w.pqAccounts()
	if len(recs) != 1 || len(res.Accounts) != 1 {
		t.Fatalf("restored %+v", recs)
	}
	if r := recs[0]; r.Branch != uint8(pq.Received) || r.Address != given.Hex() || r.State != PQDeployed || r.Address == spoof.Hex() {
		t.Fatalf("received account %+v, want %s deployed (not the spoof %s)", r, given.Hex(), spoof.Hex())
	}
}

// TestMergeRestoredKeepsOtherAddress: what a restore says of another
// address never makes an account in the wallet watch-only nor changes
// its keys.
func TestMergeRestoredKeepsOtherAddress(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	mine := testPQAccount("seed-1", 0)
	mine.Branch, mine.State, mine.Generation = uint8(pq.Received), PQDeployed, 0
	if err := w.addPQAccount(mine); err != nil {
		t.Fatal(err)
	}
	other := mine
	other.Address, other.State, other.ECDSASigner = util.Address{0x0b, 0xad}.Hex(), PQWatch, "0xbad"
	if _, err := w.mergeRestored("seed-1", "", []pqAccount{other}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	other.State, other.Generation = PQDeployed, 3
	if _, err := w.mergeRestored("seed-1", "", []pqAccount{other}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := w.pqAccounts()
	if len(got) != 1 || got[0].State != PQDeployed || got[0].Address != mine.Address || got[0].ECDSASigner != mine.ECDSASigner || got[0].Generation != 0 {
		t.Fatalf("after merging another address: %+v", got)
	}
	// The same address found watch-only still is
	same := mine
	same.State = PQWatch
	if _, err := w.mergeRestored("seed-1", "", []pqAccount{same}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.pqAccounts(); got[0].State != PQWatch {
		t.Fatalf("the same address found watch-only: %+v", got[0])
	}
}

// TestMergeRestoredPick: with a pick, only the new accounts picked come
// in, named in order; one already in the wallet is brought up to date
// whether picked or not; an empty pick adds none, a nil one all.
func TestMergeRestoredPick(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	have := testPQAccount("seed-1", 0)
	have.State = PQDeployed
	if err := w.addPQAccount(have); err != nil {
		t.Fatal(err)
	}
	a, b := testPQAccount("seed-1", 1), testPQAccount("seed-1", 2)
	a.State, b.State = PQDeployed, PQDeployed
	known := have
	known.State = PQWatch
	recs := []pqAccount{known, a, b}

	if _, err := w.mergeRestored("seed-1", "", recs, []string{"x"}, []string{}, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := w.pqAccounts()
	if len(got) != 1 || got[0].State != PQWatch {
		t.Fatalf("empty pick: %+v", got)
	}
	res, err := w.mergeRestored("seed-1", "", recs, []string{"Picked"}, []string{strings.ToLower(b.Address)}, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = w.pqAccounts()
	if len(got) != 2 || got[1].Address != b.Address || got[1].Name != "Picked" || res.Known != 1 || len(res.Accounts) != 2 {
		t.Fatalf("picked b: %+v (result %+v)", got, res)
	}
	if _, err := w.mergeRestored("seed-1", "", recs, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ = w.pqAccounts(); len(got) != 3 {
		t.Fatalf("nil pick: %+v", got)
	}
}

// TestPQRestoreChecksCode: restore checks every entry's contracts against
// the chain before it looks for the phrase's accounts (L2): an entry from
// another build, its factory deploying another account code, is refused
// with the coded pq.ErrCodeMismatch, not a "nothing found", and nothing is
// kept, the dry run's look included.
func TestPQRestoreChecksCode(t *testing.T) {
	w, n, entries := restoreChain(t)
	deployAt(t, n, entries[0], keysOf(t, phraseSeed(ownerPhrase), pq.Own, 0, 0), lax(1, 1))
	for name, spoil := range map[string]func(e *pq.Deployment){
		"factory code":  func(e *pq.Deployment) { e.FactoryCodeHash = util.Hash{1} },
		"verifier code": func(e *pq.Deployment) { e.VerifierCodeHash = util.Hash{2} },
		// What the factory deploys isn't the creation code listed
		"creation code": func(e *pq.Deployment) {
			e.AccountCreationCode = slices.Clone(e.AccountCreationCode)
			e.AccountCreationCode[len(e.AccountCreationCode)/2] ^= 0xff
		},
	} {
		bad := entries[1]
		spoil(&bad)
		w.SetPQDeployments(&pq.DeploymentList{Version: 1, Entries: []pq.Deployment{entries[0], bad}})
		for _, dry := range []bool{true, false} {
			_, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase, DryRun: dry}, testPassword)
			if !errors.Is(err, pq.ErrCodeMismatch) || ErrorCode(err) != "pq.err.codeMismatch" {
				t.Fatalf("%s (dry run %v): %v", name, dry, err)
			}
		}
		if id, _ := w.seedIDOf(ownerPhrase, ""); id != "" {
			t.Fatalf("%s: the phrase was kept", name)
		}
		if recs, _ := w.pqAccounts(); len(recs) != 0 {
			t.Fatalf("%s: accounts kept: %+v", name, recs)
		}
	}
	// The list as the chain has it: found
	w.SetPQDeployments(&pq.DeploymentList{Version: 1, Entries: entries})
	if res, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase}, testPassword); err != nil || len(res.Accounts) != 1 {
		t.Fatalf("restored %+v, %v", res, err)
	}
}

// TestPQRestoreCancelCutOff (R26): a restored account's cancel cut off as
// it went to the node (the wallet locked, so its record couldn't note it)
// says it may be out, not that it failed; the account waits on that
// cancel all the same, none is asked for again, and once it's final the
// account sends.
func TestPQRestoreCancelCutOff(t *testing.T) {
	w, n, entries := restoreChain(t)
	seed := phraseSeed(ownerPhrase)
	k := keysOf(t, seed, pq.Own, 0, 0)
	deployAt(t, n, entries[0], k, lax(3, 1))
	fund(t, n, crypto.PubkeyToAddress(k.Gas.PublicKey).Hex(), lax(1, 10))
	res, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Accounts[0].ID
	pqBeforeBroadcast = w.Lock
	t.Cleanup(func() { pqBeforeBroadcast = nil })
	sent, err := w.PQCancelPending(id, testPassword)
	pqBeforeBroadcast = nil
	if err != nil || !sent.Unsure || sent.Nonce != 0 {
		t.Fatalf("cut off: %+v, %v", sent, err)
	}
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if recs, _ := w.pqAccounts(); recs[0].Restore != RestoreCancel {
		t.Fatalf("noted though locked: %q", recs[0].Restore)
	}
	// Not asked again: waited on, the record brought up to date
	if _, err := w.PQCancelPending(id, testPassword); !errors.Is(err, ErrPQRestoreNotAsked) {
		t.Fatalf("cancelled again: %v", err)
	}
	if recs, _ := w.pqAccounts(); recs[0].Restore != RestoreWaiting || recs[0].RestoreNonce != 0 {
		t.Fatalf("not waiting on its cancel: %+v", recs[0])
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	n.MineEmpty(int(w.finalDepth()))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if recs, _ := w.pqAccounts(); recs[0].Restore != "" {
		t.Fatalf("still restoring: %q", recs[0].Restore)
	}
	intents, _ := w.intentsOf(res.Accounts[0].Address)
	if len(intents) != 1 || intents[0].State != IntentFinal {
		t.Fatalf("intents %+v", intents)
	}
}

// TestPQRestoreAgainCancelsAgain (R49): an account restored, its cancel
// final, then removed and restored once more, cancels again before it
// sends: the cancel kept from its first restore, final and below its
// nonce as found again, isn't this restore's (spec §18).
func TestPQRestoreAgainCancelsAgain(t *testing.T) {
	w, n, entries := restoreChain(t)
	seed := phraseSeed(ownerPhrase)
	k := keysOf(t, seed, pq.Own, 0, 0)
	deployAt(t, n, entries[0], k, lax(3, 1))
	fund(t, n, crypto.PubkeyToAddress(k.Gas.PublicKey).Hex(), lax(1, 10))
	res, err := w.PQRestore(PQRestoreRequest{Words: ownerPhrase}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	id := res.Accounts[0].ID
	if _, err := w.PQCancelPending(id, testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	n.MineEmpty(int(w.finalDepth()))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if recs, _ := w.pqAccounts(); recs[0].Restore != "" {
		t.Fatalf("still restoring: %q", recs[0].Restore)
	}
	if err := w.PQRemove(id, testPassword); err != nil {
		t.Fatal(err)
	}

	// Meanwhile the phrase signs elsewhere; restored again
	res, err = w.PQRestore(PQRestoreRequest{SeedID: res.Accounts[0].SeedID}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Accounts) != 1 || res.Accounts[0].Restore != RestoreCancel {
		t.Fatalf("restored again: %+v", res.Accounts)
	}
	id = res.Accounts[0].ID
	if recs, _ := w.pqAccounts(); recs[0].RestoreNonce != 1 {
		t.Fatalf("its nonce as found: %+v", recs[0])
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if recs, _ := w.pqAccounts(); recs[0].Restore != RestoreCancel {
		t.Fatalf("the earlier restore's cancel taken for this one's: %+v", recs[0])
	}
	if _, err := w.PQSend(id, bob.Hex(), "1", "", testPassword); !errors.Is(err, ErrPQRestorePending) {
		t.Fatalf("send before this restore's cancel: %v", err)
	}
	sent, err := w.PQCancelPending(id, testPassword)
	if err != nil || sent.Nonce != 1 {
		t.Fatalf("cancelled: %+v, %v", sent, err)
	}
}

// TestMergeRestoredAdoptsOnlyChecked (R35): an account in the wallet
// found deployed is adopted only once its check passed as restore looked;
// one on its way here is left to the engine, whatever restore found.
func TestMergeRestoredAdoptsOnlyChecked(t *testing.T) {
	w, _ := newTestWallet(t)
	if _, err := w.Create("Savings", testPassword); err != nil {
		t.Fatal(err)
	}
	mine := testPQAccount("seed-1", 0)
	if err := w.addPQAccount(mine); err != nil {
		t.Fatal(err)
	}
	found := mine
	found.State, found.Generation, found.Restore = PQDeployed, 2, RestoreCancel
	if _, err := w.mergeRestored("seed-1", "", []pqAccount{found}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.pqAccounts(); got[0].State != PQCreated || got[0].Generation != mine.Generation {
		t.Fatalf("adopted unchecked: %+v", got[0])
	}
	checked := map[restoredKey]bool{keyOfRestored(found): true}
	if _, err := w.mergeRestored("seed-1", "", []pqAccount{found}, nil, nil, checked); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.pqAccounts(); got[0].State != PQDeployed || got[0].Generation != 2 || got[0].Restore != RestoreCancel {
		t.Fatalf("not adopted once checked: %+v", got[0])
	}

	// On its way here: left as it is
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0] = cloneAccount(mine)
		s.Accounts[0].State, s.Accounts[0].DeployTx = PQDeploying, util.Hash{1}.Hex()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	found.State = PQWatch
	if _, err := w.mergeRestored("seed-1", "", []pqAccount{found}, nil, nil, checked); err != nil {
		t.Fatal(err)
	}
	if got, _ := w.pqAccounts(); got[0].State != PQDeploying || got[0].DeployTx != (util.Hash{1}).Hex() || got[0].Generation != mine.Generation {
		t.Fatalf("an activation on its way rewritten: %+v", got[0])
	}
}

// TestKeptRestoreCancel: a restored account waits on a record of cancels
// alone, the newest not expired, at or past its nonce as the restore found
// it; a payment's cancel, which shares the payment's record, one only
// refused, or one from before the restore (an earlier life of the account,
// removed and restored again: R49), isn't one.
func TestKeptRestoreCancel(t *testing.T) {
	cancel := intentVariant{Cancel: true}
	pay := intentVariant{}
	refused := intentVariant{Cancel: true, Refused: true}
	for _, c := range []struct {
		name    string
		intents []intentRecord
		from    uint64
		nonce   uint64
		ok      bool
	}{
		{"none", nil, 0, 0, false},
		{"a cancel", []intentRecord{{Nonce: 3, State: IntentPending, Variants: []intentVariant{cancel}}}, 0, 3, true},
		{"the newest", []intentRecord{
			{Nonce: 3, State: IntentFinal, Variants: []intentVariant{cancel}},
			{Nonce: 5, State: IntentPending, Variants: []intentVariant{cancel, refused}},
		}, 0, 5, true},
		{"expired", []intentRecord{{Nonce: 3, State: IntentExpired, Variants: []intentVariant{cancel}}}, 0, 0, false},
		{"a payment's cancel", []intentRecord{{Nonce: 3, State: IntentFinal, Variants: []intentVariant{pay, cancel}}}, 0, 0, false},
		{"only refused", []intentRecord{{Nonce: 3, State: IntentPending, Variants: []intentVariant{refused}}}, 0, 0, false},
		{"an earlier restore's, final", []intentRecord{{Nonce: 3, State: IntentFinal, Variants: []intentVariant{cancel}}}, 4, 0, false},
		{"an earlier restore's, pending", []intentRecord{{Nonce: 3, State: IntentPending, Variants: []intentVariant{cancel}}}, 4, 0, false},
		{"this restore's beside an earlier one", []intentRecord{
			{Nonce: 3, State: IntentFinal, Variants: []intentVariant{cancel}},
			{Nonce: 4, State: IntentPending, Variants: []intentVariant{cancel}},
		}, 4, 4, true},
		{"this restore's, final", []intentRecord{{Nonce: 4, State: IntentFinal, Variants: []intentVariant{cancel}}}, 4, 4, true},
	} {
		if nonce, ok := keptRestoreCancel(c.intents, c.from); nonce != c.nonce || ok != c.ok {
			t.Errorf("%s: %d, %v", c.name, nonce, ok)
		}
	}
}
