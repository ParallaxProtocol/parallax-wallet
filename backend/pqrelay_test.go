// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

// fakeRelayer is a relay service for the wallet's tests: it quotes, signs
// with its own key and submits through the test node, and can misbehave.
type fakeRelayer struct {
	t     *testing.T
	n     *berlintest.Node
	key   *ecdsa.PrivateKey
	srv   *httptest.Server
	mu    sync.Mutex
	price *big.Int
	fee   *big.Int
	// What goes wrong: "noquote", "blackhole" (takes it, sends nothing,
	// status pending), "dropped" (takes it, sends nothing, status
	// dropped), "refuse" (quotes, refuses the submit), "liar" (takes it,
	// sends nothing, answers with the hash lie and status pending)
	mode      string
	lie       util.Hash
	submitted []pq.SignedIntent
}

func newFakeRelayer(t *testing.T, n *berlintest.Node, name string) *fakeRelayer {
	t.Helper()
	k, _ := crypto.ToECDSA(crypto.Keccak256([]byte("relayer " + name)))
	f := &fakeRelayer{t: t, n: n, key: k, price: big.NewInt(1e9), fee: big.NewInt(1e12)}
	fund(t, n, f.addr().Hex(), pqLAX)
	mux := http.NewServeMux()
	mux.HandleFunc(pq.PathQuote, f.quote)
	mux.HandleFunc(pq.PathSubmit, f.submit)
	mux.HandleFunc(pq.PathStatus, f.status)
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeRelayer) addr() util.Address { return crypto.PubkeyToAddress(f.key.PublicKey) }

func (f *fakeRelayer) set(mode string) {
	f.mu.Lock()
	f.mode = mode
	f.mu.Unlock()
}

func (f *fakeRelayer) quote(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	mode, price, fee := f.mode, f.price, f.fee
	f.mu.Unlock()
	if mode == "noquote" {
		http.Error(w, "closed", http.StatusServiceUnavailable)
		return
	}
	var req pq.QuoteRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	q := &pq.Quote{GasPrice: (*hexutil.Big)(price), RelayerFee: (*hexutil.Big)(fee), ValidUntil: hexutil.Uint64(time.Now().Add(10 * time.Minute).Unix())}
	if err := pq.SignQuote(f.key, req, q); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	json.NewEncoder(w).Encode(q)
}

func (f *fakeRelayer) submit(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	mode, price := f.mode, f.price
	f.mu.Unlock()
	var req pq.SubmitRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	si, err := pq.UnpackExecute(req.Data)
	if err != nil || mode == "refuse" {
		http.Error(w, "no", http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.submitted = append(f.submitted, *si)
	f.mu.Unlock()
	if mode == "blackhole" || mode == "dropped" {
		json.NewEncoder(w).Encode(pq.SubmitResponse{TxHash: crypto.Keccak256Hash(req.Data)})
		return
	}
	if mode == "liar" {
		f.mu.Lock()
		lie := f.lie
		f.mu.Unlock()
		json.NewEncoder(w).Encode(pq.SubmitResponse{TxHash: lie})
		return
	}
	g, _ := pq.GasFromIntent(&si.Intent)
	ec := client.NewClient(f.n.RPC)
	nonce, _ := ec.PendingNonceAt(context.Background(), f.addr())
	tx, _ := types.SignTx(types.NewTransaction(nonce, req.To, new(big.Int), g, price, req.Data), types.LatestSignerForChainID(big.NewInt(2110)), f.key)
	if err := ec.SendTransaction(context.Background(), tx); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	json.NewEncoder(w).Encode(pq.SubmitResponse{TxHash: tx.Hash()})
}

func (f *fakeRelayer) status(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	mode := f.mode
	f.mu.Unlock()
	state := pq.RelayPending
	if mode == "dropped" {
		state = pq.RelayDropped
	}
	json.NewEncoder(w).Encode(pq.Status{State: state})
}

func (f *fakeRelayer) taken() []pq.SignedIntent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]pq.SignedIntent(nil), f.submitted...)
}

// relayedPQ is deployedPQ with its fee reserve off, so every payment goes
// through the relay services given.
func relayedPQ(t *testing.T, relayers ...string) (*Wallet, *berlintest.Node, PQAccountView, pqAccount) {
	t.Helper()
	w, n, v, rec := deployedPQ(t)
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Settings.FeeReserve = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return w, n, v, rec
}

func useRelayers(w *Wallet, fs ...*fakeRelayer) {
	var urls []string
	for _, f := range fs {
		urls = append(urls, f.srv.URL)
	}
	w.node.cfg.cfg.PQRelayers = urls
}

// TestPQRouteB: with the gas key out of it, a payment goes through a relay
// service, signed to pay that service alone, and the service is paid back
// with its fee (§8.5).
func TestPQRouteB(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), "1", testPassword); !errors.Is(err, ErrPQFeeReserve) {
		t.Fatalf("no relay service set up: %v", err)
	}
	r := newFakeRelayer(t, n, "one")
	useRelayers(w, r)
	before := balanceOf(t, n, r.addr().Hex())
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword)
	if err != nil || res.Queued || res.Hash == "" {
		t.Fatalf("PQSend = %+v, %v", res, err)
	}
	got := r.taken()
	if len(got) != 1 || got[0].Intent.RefundReceiver != r.addr() || got[0].Intent.RelayerFee.Cmp(r.fee) != 0 {
		t.Fatalf("the relayer got %+v", got)
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid")
	}
	if balanceOf(t, n, r.addr().Hex()).Cmp(before) <= 0 {
		t.Fatal("the relay service wasn't paid back with its fee")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); in[0].State != IntentMined {
		t.Fatalf("state %s", in[0].State)
	}
}

// TestPQRelayerCaps: a service quoting above the policy's price, or a fee
// above 25% of the refund, is skipped for the next (§8.5, D8).
func TestPQRelayerCaps(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	dear := newFakeRelayer(t, n, "dear")
	dear.price = big.NewInt(2e9) // above 1.25 × 1 gwei
	greedy := newFakeRelayer(t, n, "greedy")
	greedy.fee = lax(1, 100) // far above 25% of a ~0.0025 LAX refund
	fair := newFakeRelayer(t, n, "fair")
	useRelayers(w, dear, greedy, fair)
	if _, err := w.PQSend(v.ID, bob.Hex(), "1", testPassword); err != nil {
		t.Fatal(err)
	}
	if len(dear.taken()) != 0 || len(greedy.taken()) != 0 || len(fair.taken()) != 1 {
		t.Fatalf("taken: dear %d, greedy %d, fair %d", len(dear.taken()), len(greedy.taken()), len(fair.taken()))
	}
	// Signed for at most 1.25 × the policy price, whatever was quoted
	if got := fair.taken()[0].Intent.MaxGasPrice; got.Cmp(big.NewInt(1.25e9)) > 0 {
		t.Fatalf("maxGasPrice %s", got)
	}
}

// TestPQHandOff: a service that takes a payment and sends nothing is
// handed off from after 3 blocks unseen, the same nonce signed for the
// next; one reporting it dropped at once. The payment is made once, and a
// hand-off holds nothing new back (§8.5 step 3).
func TestPQHandOff(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	hole := newFakeRelayer(t, n, "hole")
	hole.set("blackhole")
	good := newFakeRelayer(t, n, "good")
	useRelayers(w, hole, good)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	if len(hole.taken()) != 1 || len(good.taken()) != 0 {
		t.Fatal("not with the first service")
	}
	// Two blocks unseen: too soon to hand off
	n.MineEmpty(2)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(good.taken()) != 0 {
		t.Fatal("handed off before 3 blocks")
	}
	n.MineEmpty(1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(good.taken()) != 1 || good.taken()[0].Intent.Nonce.Sign() != 0 {
		t.Fatal("not handed to the next service at the same nonce")
	}
	// Queued meanwhile, not held back by the hand-off
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), testPassword); err != nil || !res.Queued {
		t.Fatalf("queue: %+v, %v", res, err)
	}
	if q, _ := w.PQQuote(v.ID, carol.Hex(), "1"); q.Blocked {
		t.Fatal("a hand-off blocked new payments")
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid exactly once")
	}

	// Reported dropped: handed off on the next look, no wait
	w2, n2, v2, _ := relayedPQ(t)
	drop := newFakeRelayer(t, n2, "drop")
	drop.set("dropped")
	next := newFakeRelayer(t, n2, "next")
	useRelayers(w2, drop, next)
	if _, err := w2.PQSend(v2.ID, bob.Hex(), "1", testPassword); err != nil {
		t.Fatal(err)
	}
	if err := w2.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(next.taken()) != 1 {
		t.Fatal("a dropped payment wasn't handed off at once")
	}
}

// TestPQRelayerNamesAnotherTx: a service that answers with the hash of a
// real transaction that isn't the payment's has failed for sure: passed
// over at once when that transaction is known as it answers, handed off
// as soon as it's seen after, without waiting 3 blocks (§8.5 step 3).
func TestPQRelayerNamesAnotherTx(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	liar := newFakeRelayer(t, n, "liar")
	good := newFakeRelayer(t, n, "good")
	useRelayers(w, liar, good)

	// Known already: the next service takes it in the same send
	known := funderTx(t, n, pqFunder, &carol, big.NewInt(1), 21_000, nil)
	n.Mine(known)
	liar.lie = known.Hash()
	liar.set("liar")
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	if len(liar.taken()) != 1 || len(good.taken()) != 1 {
		t.Fatalf("taken: liar %d, good %d", len(liar.taken()), len(good.taken()))
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid")
	}

	// Unknown when it answers, mined a block later: handed off then
	later := funderTx(t, n, pqFunder, &carol, big.NewInt(1), 21_000, nil)
	liar.mu.Lock()
	liar.lie = later.Hash()
	liar.mu.Unlock()
	if _, err := w.PQSend(v.ID, dave.Hex(), lax(1, 10).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	if len(liar.taken()) != 2 || len(good.taken()) != 1 {
		t.Fatalf("taken: liar %d, good %d", len(liar.taken()), len(good.taken()))
	}
	n.Mine(later)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if got := good.taken(); len(got) != 2 || got[1].Intent.Nonce.Uint64() != 1 {
		t.Fatal("not handed to the next service a block after the false hash was seen")
	}
	minePool(t, n)
	if balanceOf(t, n, dave.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("dave wasn't paid")
	}
}

// TestPQOpenIntent: with every service failing to quote, an open intent,
// paying whoever submits it, goes to one service at a time (§8.5 step 4).
func TestPQOpenIntent(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	a := newFakeRelayer(t, n, "a")
	b := newFakeRelayer(t, n, "b")
	a.set("noquote")
	b.set("noquote")
	useRelayers(w, a, b)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword); err != nil {
		t.Fatal(err)
	}
	// Offered to the first only
	if len(a.taken()) != 1 || len(b.taken()) != 0 {
		t.Fatalf("offered to a %d, b %d", len(a.taken()), len(b.taken()))
	}
	in := a.taken()[0].Intent
	if in.RefundReceiver != (util.Address{}) || in.Deadline.Uint64() > n.Head().Time()+uint64(pq.DeadlineOpen.Seconds())+1 {
		t.Fatalf("not an open intent: receiver %s deadline %s", in.RefundReceiver.Hex(), in.Deadline)
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid")
	}
}

// TestPQCancelThroughRelayer: with the gas key out of it, a cancel goes
// through a relay service too, and wins over a payment a service holds.
func TestPQCancelThroughRelayer(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	hole := newFakeRelayer(t, n, "hole")
	good := newFakeRelayer(t, n, "good")
	hole.set("blackhole")
	useRelayers(w, hole, good)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), testPassword)
	if err != nil {
		t.Fatal(err)
	}
	hole.set("refuse") // it takes nothing more
	if _, err := w.PQCancel(v.ID, sent.Nonce, testPassword); err != nil {
		t.Fatal(err)
	}
	if len(good.taken()) != 1 || len(good.taken()[0].Intent.Calls) != 0 {
		t.Fatal("the cancel didn't go through the next service")
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ := intentsOf(t, w, v.ID)
	if !in[0].Cancel || balanceOf(t, n, bob.Hex()).Sign() != 0 {
		t.Fatalf("cancel didn't win: %+v", in[0])
	}
}

// TestPQTopUpThroughRelayer: a gas key too low to submit gets its top-up
// in a payment a relay service sends (§8.5).
func TestPQTopUpThroughRelayer(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	r := newFakeRelayer(t, n, "r")
	useRelayers(w, r)
	// The gas key spends its float (the wallet hasn't looked since)
	seed, _ := pq.SeedFromMnemonic(ownerPhrase, "")
	p, _ := pq.GasKeyPath(2110, pq.Own, 0)
	gk, _ := pq.DeriveECDSA(seed, p)
	st, _ := n.BC.StateAt(n.Head().Root())
	bal := st.GetBalance(util.HexToAddress(rec.GasKey))
	out, _ := types.SignTx(types.NewTransaction(st.GetNonce(util.HexToAddress(rec.GasKey)), util.Address{0xee}, new(big.Int).Sub(bal, big.NewInt(21_000e9)), 21_000, big.NewInt(1e9), nil), types.LatestSignerForChainID(big.NewInt(2110)), gk)
	n.Mine(out)
	if _, err := w.PQSend(v.ID, bob.Hex(), "1", testPassword); err != nil {
		t.Fatal(err)
	}
	got := r.taken()
	if len(got) != 1 {
		t.Fatal("not through the relay service")
	}
	topUp := false
	for _, c := range got[0].Intent.Calls {
		if strings.EqualFold(c.Target.Hex(), rec.GasKey) && c.Value.Sign() > 0 {
			topUp = true
		}
	}
	if !topUp {
		t.Fatal("no top-up in the relayed payment")
	}
	minePool(t, n)
	if balanceOf(t, n, rec.GasKey).Cmp(lax(1, 1000)) < 0 {
		t.Fatal("the gas key wasn't topped up")
	}
}

func TestValidateRelayers(t *testing.T) {
	g := defaultGUIConfig()
	g.PQRelayers = []string{"https://relay.example", "http://abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuv.onion"}
	if err := ValidateConfig(g); err != nil {
		t.Fatalf("good relay services refused: %v", err)
	}
	g.PQRelayers = []string{"http://relay.example"}
	if err := ValidateConfig(g); err == nil {
		t.Fatal("plain http to a public host accepted")
	}
	g.PQRelayers = make([]string, maxPQRelayers+1)
	for i := range g.PQRelayers {
		g.PQRelayers[i] = "https://r.example"
	}
	if err := ValidateConfig(g); err == nil {
		t.Fatal("too many relay services accepted")
	}
}
