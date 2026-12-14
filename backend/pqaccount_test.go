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
	"testing"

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
	return w, n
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

// TestPQCreateAndActivateByDeposit: a new user's account is made under a
// new 24-word phrase after its checks, receives at a one-time address, and
// is activated by that address's first sweep once it holds enough; its
// address is shown only once the activation is 12 blocks deep (§7.3, §9).
func TestPQCreateAndActivateByDeposit(t *testing.T) {
	if testing.Short() {
		t.Skip("makes and checks SLH-DSA keys")
	}
	w, n := pqWallet(t)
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
	if view.State != PQCreated || view.Address != "" || view.Name != "Vault" {
		t.Fatalf("new account %+v: its address shows before activation", view)
	}
	if len(w.Info().Accounts) != plain {
		t.Fatal("the owner phrase made a plain account")
	}
	if !slices.ContainsFunc(w.Info().Seeds, func(s SeedInfo) bool { return s.ID == view.SeedID && s.QuantumSafe }) {
		t.Fatal("the owner phrase isn't marked")
	}

	dep, err := w.PQDepositAddress(view.ID, DepositOneTime, "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	need, err := w.PQActivationNeeded(view.ID)
	if err != nil {
		t.Fatal(err)
	}
	needWei, _ := new(big.Int).SetString(need, 10)
	t.Logf("a first deposit needs %s wei", need)

	// Too little: it waits, marked as funded, nothing sent
	fund(t, n, dep.Address, new(big.Int).Div(needWei, big.NewInt(2)))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	v := onlyPQ(t, w)
	if v.State != PQCreated || !v.Deposits[0].Funded || n.Prl.TxPool().Pending(false) != nil && len(n.Prl.TxPool().Pending(false)) != 0 {
		t.Fatalf("too small a deposit: %+v", v)
	}

	// Enough: the first sweep deploys it and funds the fee reserve, in
	// one broadcast
	fund(t, n, dep.Address, pqLAX)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if v := onlyPQ(t, w); v.State != PQDeploying || v.Address != "" {
		t.Fatalf("after the first sweep: %+v", v)
	}
	rs := minePool(t, n)
	if len(rs) != 2 || rs[0].Status != types.ReceiptStatusSuccessful || rs[1].Status != types.ReceiptStatusSuccessful {
		t.Fatalf("the activation's transactions: %d, %+v", len(rs), rs)
	}
	recs, _ := w.pqAccounts()
	rec := recs[0]
	if len(balanceOf(t, n, rec.Address).Bits()) == 0 {
		t.Fatal("the account holds nothing")
	}
	// 11 deep: still not shown
	n.MineEmpty(10)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if v := onlyPQ(t, w); v.State != PQDeploying || v.Address != "" {
		t.Fatalf("11 deep: %+v", v)
	}
	n.MineEmpty(1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	v = onlyPQ(t, w)
	if v.State != PQDeployed || !strings.EqualFold(v.Address, rec.Address) || v.BalanceWei == "" {
		t.Fatalf("12 deep: %+v", v)
	}
	if balanceOf(t, n, rec.GasKey).Sign() == 0 {
		t.Fatal("the fee reserve wasn't funded")
	}
	if balanceOf(t, n, dep.Address).Sign() != 0 && balanceOf(t, n, dep.Address).Cmp(lax(1, 1000)) > 0 {
		t.Fatalf("the deposit kept %s", balanceOf(t, n, dep.Address))
	}

	// Activated, a later deposit is swept to the account itself
	before := balanceOf(t, n, rec.Address)
	fund(t, n, dep.Address, lax(1, 2))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if got := new(big.Int).Sub(balanceOf(t, n, rec.Address), before); got.Cmp(lax(49, 100)) < 0 {
		t.Fatalf("the sweep moved %s", got)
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
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(1, 1000).String(), testPassword); !errors.Is(err, ErrPQActivation) {
		t.Fatalf("0.001 LAX: %v", err)
	}
	sent, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	rs := minePool(t, n)
	if len(rs) != 2 || rs[0].TxHash.Hex() != sent.Hash {
		t.Fatalf("mined %d transactions", len(rs))
	}
	if _, err := w.PQActivateFrom(view.ID, acc.Address, lax(2, 100).String(), testPassword); err == nil {
		t.Fatal("activated twice")
	}
	n.MineEmpty(11)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if v := onlyPQ(t, w); v.State != PQDeployed || v.Address == "" {
		t.Fatalf("after activation: %+v", v)
	}
	// The phrase's next account takes the next index
	second, err := w.PQCreate(PQCreateRequest{SeedID: seedID}, testPassword)
	if err != nil || second.Index != 1 {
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
	if _, err := w.PQCreate(PQCreateRequest{Words: strings.Join(words, " ")}, testPassword); !errors.Is(err, pq.ErrCodeMismatch) {
		t.Fatalf("a listed verifier that isn't on chain: %v", err)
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

// TestPQGapRules: no account while the 20 before it are unused; no
// one-time deposit address while 20 haven't been funded (§6.2, §9.2).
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

	// Deposit addresses need a real owner phrase to derive from
	w.pq.mu.Lock()
	w.keyMu.Lock()
	seedID, err := w.storeOwnerSeed(ownerPhrase, "", testPassword, true)
	w.keyMu.Unlock()
	w.pq.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	a := testPQAccount(seedID, 0)
	a.ChainID = 2110
	a.Address = util.Address{0xab}.Hex()
	if err := w.addPQAccount(a); err != nil {
		t.Fatal(err)
	}
	id := pqID(a)
	seen := map[string]bool{}
	for range pqGap {
		d, err := w.PQDepositAddress(id, DepositOneTime, "", testPassword)
		if err != nil {
			t.Fatal(err)
		}
		if seen[d.Address] {
			t.Fatal("a deposit address repeated")
		}
		seen[d.Address] = true
	}
	if _, err := w.PQDepositAddress(id, DepositOneTime, "", testPassword); !errors.Is(err, ErrPQDepositGap) {
		t.Fatalf("21st unfunded: %v", err)
	}
	// A pool's address is kept and named, whatever the one-time ones
	pool, err := w.PQDepositAddress(id, DepositPool, "2Miners", testPassword)
	if err != nil || pool.Kind != DepositPool || pool.Name != "2Miners" {
		t.Fatalf("pool address: %+v, %v", pool, err)
	}
	// Derived where the spec says: m/44'/60'/2110'/2'/0'/j'
	seed, _ := pq.SeedFromMnemonic(ownerPhrase, "")
	p, _ := pq.DepositPath(2110, pq.Own, 0, 0)
	k, _ := pq.DeriveECDSA(seed, p)
	if !seen[crypto.PubkeyToAddress(k.PublicKey).Hex()] {
		t.Fatal("deposit 0 isn't at its path")
	}
	if _, err := w.PQDepositAddress(id, "other", "", testPassword); err == nil {
		t.Fatal("an unknown kind accepted")
	}
	if _, err := w.PQDepositAddress("pq:nope", DepositOneTime, "", testPassword); !errors.Is(err, ErrUnknownPQ) {
		t.Fatalf("unknown account: %v", err)
	}
}
