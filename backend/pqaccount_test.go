// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
	"github.com/ParallaxProtocol/parallax/v2/validation"
)

var (
	pqLAX     = new(big.Int).Exp(big.NewInt(10), big.NewInt(18), nil)
	pqFunder  = mustKey("pq test funder")
	pqFactory = util.Address{0xfa, 0xc7}
	pqVerif   = util.Address{0x5e, 0x1f}
)

func mustKey(s string) *ecdsa.PrivateKey {
	k, _ := crypto.ToECDSA(crypto.Keccak256([]byte(s)))
	return k
}

func lax(n, d int64) *big.Int {
	return new(big.Int).Div(new(big.Int).Mul(pqLAX, big.NewInt(n)), big.NewInt(d))
}

// pqArtifact reads a contract pinned in backend/pq/testdata.
func pqArtifact(t *testing.T, name string) (creation, runtime []byte) {
	t.Helper()
	b, err := os.ReadFile("pq/testdata/contracts/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var a struct{ Creation, Runtime hexutil.Bytes }
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	return a.Creation, a.Runtime
}

// pqTestEntry is the deployment-list entry of the contracts placed by
// pqWallet's genesis.
func pqTestEntry(t *testing.T) pq.Deployment {
	creation, runtime := pqArtifact(t, "PQAccount")
	_, fac := pqArtifact(t, "PQAccountFactory")
	_, ver := pqArtifact(t, "SlhDsaSha2_128sVerifier")
	return pq.Deployment{
		ChainID: 2110, Factory: pqFactory, FactoryCodeHash: crypto.Keccak256Hash(fac), Verifier: pqVerif,
		VerifierCodeHash: crypto.Keccak256Hash(ver), Helpers: []pq.Helper{}, AccountCodeHash: crypto.Keccak256Hash(runtime),
		AccountCreationCode: creation, KeyType: pq.KeyTypeSLHDSA128s, VerifyGasBound: 1_570_000,
	}
}

// pqWallet is an unlocked wallet on a node running a chain with mainnet's
// rules, the listed contracts in its genesis, and a funded plain account.
func pqWallet(t *testing.T) (*Wallet, *berlintest.Node) {
	t.Helper()
	w, _ := newTestWallet(t)
	_, fac := pqArtifact(t, "PQAccountFactory")
	_, ver := pqArtifact(t, "SlhDsaSha2_128sVerifier")
	n := berlintest.StartNode(t, 2110, validation.GenesisAlloc{
		crypto.PubkeyToAddress(pqFunder.PublicKey): {Balance: new(big.Int).Mul(pqLAX, big.NewInt(1000))},
		pqFactory: {Balance: new(big.Int), Code: fac},
		pqVerif:   {Balance: new(big.Int), Code: ver},
	})
	// The history index, not started: a short chain reads from the blocks
	idx, err := openHistoryIndex(t.TempDir(), n.Prl.BlockChain(), n.Prl.ChainDb())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(idx.Close)
	w.node = &NodeController{cfg: &ConfigStore{cfg: defaultGUIConfig(), path: filepath.Join(t.TempDir(), "gui.json")}, stack: n.Stack, parallax: n.Prl, history: idx}
	w.ready = func() error { return nil }
	w.SetPQDeployments(&pq.DeploymentList{Version: 1, Entries: []pq.Deployment{pqTestEntry(t)}})
	indexChecks(w, idx)
	return w, n
}

// indexChecks has the history index check quantum-safe accounts against
// the deployment list the test gave the wallet, as it checks them against
// the shipped one the wallet uses outside tests: what the index writes on
// an account's word alone (blockUses) needs it to know the account
// genuine. The index isn't running yet.
func indexChecks(w *Wallet, idx *historyIndex) {
	idx.codes = w.node.accountCodes(idx.bc)
}

// fund pays to from the test funder, in a block.
func fund(t *testing.T, n *berlintest.Node, to string, value *big.Int) {
	t.Helper()
	from := crypto.PubkeyToAddress(pqFunder.PublicKey)
	st, _ := n.BC.StateAt(n.Head().Root())
	tx, err := types.SignTx(types.NewTransaction(st.GetNonce(from), util.HexToAddress(to), value, 60_000, big.NewInt(1e9), nil),
		types.LatestSignerForChainID(big.NewInt(2110)), pqFunder)
	if err != nil {
		t.Fatal(err)
	}
	if _, rs := n.Mine(tx); rs[0].Status != types.ReceiptStatusSuccessful {
		t.Fatal("funding failed")
	}
}

// minePool mines what waits in the node's pool, nonce order kept.
func minePool(t *testing.T, n *berlintest.Node) types.Receipts {
	t.Helper()
	var txs []*types.Transaction
	for _, list := range n.Prl.TxPool().Pending(false) {
		txs = append(txs, list...)
	}
	_, rs := n.Mine(txs...)
	return rs
}

func balanceOf(t *testing.T, n *berlintest.Node, addr string) *big.Int {
	t.Helper()
	st, _ := n.BC.StateAt(n.Head().Root())
	return st.GetBalance(util.HexToAddress(addr))
}

func onlyPQ(t *testing.T, w *Wallet) PQAccountView {
	t.Helper()
	list, err := w.PQAccounts()
	if err != nil || len(list) != 1 {
		t.Fatalf("PQAccounts = %+v, %v", list, err)
	}
	return list[0]
}

// TestPQCreate: a new user's account is made under a new 24-word phrase
// after its checks, listed with its address, its phrase marked (§7.3).
func TestPQCreate(t *testing.T) {
	if testing.Short() {
		t.Skip("makes and checks SLH-DSA keys")
	}
	w, _ := pqWallet(t)
	plain := len(w.Info().Accounts)
	words, err := w.PQNewWords()
	if err != nil || len(words) != 24 {
		t.Fatalf("PQNewWords = %d words, %v", len(words), err)
	}
	if _, err := w.PQCreate(PQCreateRequest{Words: strings.Join(words[:12], " "), Confirmed: true}, testPassword); !errors.Is(err, ErrOwnerSeedLength) {
		t.Fatalf("12 words: %v", err)
	}
	view, err := w.PQCreate(PQCreateRequest{Words: strings.Join(words, " "), Confirmed: true, Name: "Vault"}, testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if view.State != PQCreated || view.Address == "" || view.Name != "Vault" {
		t.Fatalf("new account %+v", view)
	}
	// Listed as the one new account, quantum-safe, with its address: the
	// owner phrase made no plain account
	if accs := w.Info().Accounts; len(accs) != plain+1 ||
		!slices.ContainsFunc(accs, func(a WalletAccount) bool {
			return a.ID == view.ID && a.Kind == KindPQ && a.Address == view.Address
		}) {
		t.Fatalf("after creating: %+v", accs)
	}
	if !slices.ContainsFunc(w.Info().Seeds, func(s SeedInfo) bool { return s.ID == view.SeedID && s.QuantumSafe }) {
		t.Fatal("the owner phrase isn't marked")
	}
	// Made here, so the weakest-copy warning isn't shown for it (§6.1); a
	// standard phrase, which may be typed into other wallets, isn't so marked
	if !slices.ContainsFunc(w.Info().Seeds, func(s SeedInfo) bool { return s.ID == view.SeedID && s.MadeHere }) {
		t.Fatal("the new owner phrase isn't marked made here")
	}
	standard, err := w.CreateSeed("Standard", testPassword, "")
	if err != nil {
		t.Fatal(err)
	}
	if slices.ContainsFunc(w.Info().Seeds, func(s SeedInfo) bool { return s.ID == standard.SeedID && s.MadeHere }) {
		t.Fatal("a standard phrase is marked made here")
	}

	// Its activation starts at what it's suggested to bring in: 0.01 LAX at least
	need, err := w.PQActivationNeeded(view.ID)
	if err != nil {
		t.Fatal(err)
	}
	if needWei, _ := new(big.Int).SetString(need, 10); needWei == nil || needWei.Cmp(minActivation) < 0 {
		t.Fatalf("activation needs %s", need)
	}
}

// TestPQActivateFromAccount: an account activated by a payment from one of
// the wallet's plain accounts, for an existing phrase reused after the
// warning (§6.1, §9.2).
func TestPQActivateFromAccount(t *testing.T) {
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
	if view.Index != 0 {
		t.Fatalf("index %d", view.Index)
	}
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(1, 1000).String(), "", testPassword); !errors.Is(err, ErrPQActivation) {
		t.Fatalf("0.001 LAX: %v", err)
	}
	// Its review's quote: the least, the fee and the reserve, and the total they make
	q, err := w.PQActivationQuote(view.ID, acc.Address, lax(2, 100).String())
	if err != nil {
		t.Fatal(err)
	}
	sum := new(big.Int)
	for _, x := range []string{q.ValueWei, q.FeeWei, q.ReserveWei} {
		v, _ := new(big.Int).SetString(x, 10)
		sum.Add(sum, v)
	}
	if !q.Sufficient || q.MinValueWei != minActivation.String() || q.TotalWei != sum.String() || q.FeeWei == "0" {
		t.Fatalf("quote %+v", q)
	}
	if low, err := w.PQActivationQuote(view.ID, acc.Address, lax(1, 1000).String()); err != nil || low.Sufficient {
		t.Fatalf("0.001 LAX quoted as enough: %+v, %v", low, err)
	}
	sent, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	rs := minePool(t, n)
	if len(rs) != 2 || rs[0].TxHash.Hex() != sent.Hash {
		t.Fatalf("mined %d transactions", len(rs))
	}
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword); err == nil {
		t.Fatal("activated twice")
	}
	if _, err := w.PQActivationQuote(view.ID, acc.Address, lax(2, 100).String()); err == nil {
		t.Fatal("quoted an activation of an account activating")
	}
	// One block short of the confirmations set: still activating
	n.MineEmpty(int(w.finalDepth()) - 2)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if v := onlyPQ(t, w); v.State != PQDeploying {
		t.Fatalf("one short of final: %+v", v)
	}
	n.MineEmpty(1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	v := onlyPQ(t, w)
	if v.State != PQDeployed || v.Address == "" || v.BalanceWei == "" || v.BalanceWei == "0" {
		t.Fatalf("after activation: %+v", v)
	}
	recs, _ := w.pqAccounts()
	if balanceOf(t, n, recs[0].GasKey).Sign() == 0 {
		t.Fatal("the fee reserve wasn't funded")
	}
	// The phrase's next account takes the next index
	second, err := w.PQCreate(PQCreateRequest{SeedID: seedID}, testPassword)
	if err != nil || second.Index != 1 {
		t.Fatalf("second account: %+v, %v", second, err)
	}
}

// TestPQAdoptsDeployed: an account someone else deployed and moved the
// nonce of (with the leaked intents of a dry run that went to their node,
// here a rotation of its own phrase's) isn't dry-run at its activation,
// which would fail every time: it's brought up to date as a restore does,
// nothing sent. One deployed before it's made is made deployed.
func TestPQAdoptsDeployed(t *testing.T) {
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
	if err != nil || view.State != PQCreated {
		t.Fatalf("PQCreate = %+v, %v", view, err)
	}
	entry := pqTestEntry(t)
	seed := phraseSeed(ownerPhrase)
	account := deployAt(t, n, entry, keysOf(t, seed, pq.Own, 0, 0), lax(1, 100))
	if account.Hex() != view.Address {
		t.Fatalf("deployed %s, the wallet has %s", account.Hex(), view.Address)
	}
	rotateTo(t, n, entry, account, 0, keysOf(t, seed, pq.Own, 0, 0), keysOf(t, seed, pq.Own, 0, 1), 1)

	before := balanceOf(t, n, acc.Address)
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), "", testPassword); !errors.Is(err, ErrPQAlreadyActive) {
		t.Fatalf("activating a deployed account: %v, want ErrPQAlreadyActive", err)
	}
	if len(n.Prl.TxPool().Pending(false)) != 0 || balanceOf(t, n, acc.Address).Cmp(before) != 0 {
		t.Fatal("an activation of a deployed account sent something")
	}
	recs, _ := w.pqAccounts()
	if a := recs[0]; a.State != PQDeployed || a.Generation != 1 || a.Restore != RestoreCancel || a.DeployedBlock == 0 ||
		a.ECDSASigner != keysOf(t, seed, pq.Own, 0, 1).LegAddress().Hex() {
		t.Fatalf("after the activation found it deployed: %+v", a)
	}

	// Deployed before it's made: made deployed, with no dry run
	next := deployAt(t, n, entry, keysOf(t, seed, pq.Own, 1, 0), lax(1, 100))
	second, err := w.PQCreate(PQCreateRequest{SeedID: seedID}, testPassword)
	if err != nil || second.Index != 1 || second.Address != next.Hex() || second.State != PQDeployed {
		t.Fatalf("second account: %+v, %v", second, err)
	}
}

// TestPQCreateFailsCleanly: an account whose checks fail leaves nothing
// behind, neither the account nor its new phrase (implementation plan
// §4.3).
func TestPQCreateFailsCleanly(t *testing.T) {
	if testing.Short() {
		t.Skip("makes SLH-DSA keys")
	}
	w, _ := pqWallet(t)
	bad := pqTestEntry(t)
	bad.VerifierCodeHash = crypto.Keccak256Hash([]byte("not the verifier"))
	w.SetPQDeployments(&pq.DeploymentList{Version: 1, Entries: []pq.Deployment{bad}})
	seeds := len(w.Info().Seeds)
	words, _ := w.PQNewWords()
	if _, err := w.PQCreate(PQCreateRequest{Words: strings.Join(words, " ")}, testPassword); !errors.Is(err, pq.ErrCodeMismatch) || ErrorCode(err) != "pq.err.codeMismatch" {
		t.Fatalf("a listed verifier that isn't on chain: %v (%s)", err, ErrorCode(err))
	}
	// A verifier that's on chain but refuses: the liveness check stops it
	wrong := pqTestEntry(t)
	_, fac := pqArtifact(t, "PQAccountFactory")
	wrong.Verifier, wrong.VerifierCodeHash = pqFactory, crypto.Keccak256Hash(fac)
	w.SetPQDeployments(&pq.DeploymentList{Version: 1, Entries: []pq.Deployment{wrong}})
	if _, err := w.PQCreate(PQCreateRequest{Words: strings.Join(words, " ")}, testPassword); !errors.Is(err, pq.ErrLiveness) {
		t.Fatalf("a wrong verifier: %v", err)
	}
	if len(w.Info().Seeds) != seeds {
		t.Fatal("the phrase was kept though nothing was created")
	}
	if list, _ := w.pqAccounts(); len(list) != 0 {
		t.Fatal("an account was kept")
	}
	w.SetPQDeployments(&pq.DeploymentList{Version: 1})
	if _, err := w.PQCreate(PQCreateRequest{Words: strings.Join(words, " ")}, testPassword); !errors.Is(err, ErrPQNoDeployment) {
		t.Fatalf("no deployment: %v", err)
	}
}

// TestPQGapRules: no account while the 20 before it are unused (§6.2).
func TestPQGapRules(t *testing.T) {
	w, _ := pqWallet(t)
	for i := range uint32(pqGap) {
		a := testPQAccount("seed-g", i)
		a.ChainID = 2110
		if err := w.addPQAccount(a); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.PQCreate(PQCreateRequest{SeedID: "seed-g"}, testPassword); !errors.Is(err, ErrPQAccountGap) {
		t.Fatalf("21st unused account: %v", err)
	}
}

// TestPQCreateDoesntHoldTheStore: while an account's checks run, the
// account list still answers, and the checks tell their progress: each
// signature that passed, then the dry run.
func TestPQCreateDoesntHoldTheStore(t *testing.T) {
	if testing.Short() {
		t.Skip("makes and checks SLH-DSA keys")
	}
	w, _ := pqWallet(t)
	words, err := w.PQNewWords()
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []PQCreateProgress
	first := make(chan struct{})
	var once sync.Once
	w.SetPQCreateEmitter(func(p PQCreateProgress) {
		mu.Lock()
		got = append(got, p)
		mu.Unlock()
		if p.Done > 0 {
			once.Do(func() { close(first) })
		}
	})
	made := make(chan error, 1)
	go func() {
		_, err := w.PQCreate(PQCreateRequest{Words: strings.Join(words, " "), Confirmed: true}, testPassword)
		made <- err
	}()
	select {
	case <-first:
	case err := <-made:
		t.Fatalf("made before any progress: %v", err)
	case <-time.After(time.Minute):
		t.Fatal("no progress")
	}
	listed := make(chan struct{})
	go func() {
		w.Info()
		close(listed)
	}()
	select {
	case <-listed:
	case <-time.After(time.Second):
		t.Fatal("the account list waited for the checks")
	}
	if err := <-made; err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	last, dry := 0, false
	for _, p := range got {
		switch p.Stage {
		case "signatures":
			if dry || p.Total != pq.LivenessChecks || p.Done < 0 || p.Done > p.Total {
				t.Fatalf("progress %+v after %v", p, got)
			}
			last = max(last, p.Done)
		case "dryRun":
			dry = true
		}
	}
	if last != pq.LivenessChecks || !dry {
		t.Fatalf("progress ended at %d, dry run %v", last, dry)
	}
}
