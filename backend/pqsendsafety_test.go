// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"errors"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// waitPool waits until n transactions wait in the node's pool.
func waitPool(t *testing.T, w func() int, n int) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); w() != n; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("%d transactions in the pool, want %d", w(), n)
		}
	}
}

// editIntents changes the kept intents as f says, as another computer, or
// time, would have.
func editIntents(t *testing.T, w *Wallet, f func([]intentRecord)) {
	t.Helper()
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	list, err := w.loadIntentsLocked()
	if err != nil {
		t.Fatal(err)
	}
	f(list)
	if err := w.saveIntentsLocked(list); err != nil {
		t.Fatal(err)
	}
}

// TestPQRelayUnsureKeepsPayment: a relay service that sends the payment
// and then answers 500 may hold it: the payment stays kept and waiting,
// the user isn't told it failed, and the next payment waits for it rather
// than being signed at the next nonce. Each is paid once (H1).
func TestPQRelayUnsureKeepsPayment(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	r := newFakeRelayer(t, n, "r")
	r.set("sent500")
	useRelayers(w, r)
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || res.Queued || res.Nonce != 0 {
		t.Fatalf("PQSend = %+v, %v", res, err)
	}
	if len(r.taken()) != 1 {
		t.Fatalf("offered %d times: an open intent went too", len(r.taken()))
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentPending || in[0].Calls[0].To != bob.Hex() {
		t.Fatalf("not kept waiting: %+v", in)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("the next payment: %+v, %v", res, err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 || balanceOf(t, n, carol.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatalf("paid bob %s, carol %s", balanceOf(t, n, bob.Hex()), balanceOf(t, n, carol.Hex()))
	}
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 2 || in[1].Nonce != 0 || in[1].State != IntentMined || in[1].Foreign || !in[1].Success {
		t.Fatalf("intents %+v", in)
	}
}

// TestPQRelayRefusedButRun: every service refusing a payment the user
// asks for says nothing was sent (its own code), and shows nothing. A
// service that ran it while saying no is caught: until the engine has
// seen the nonce used, a payment the user asks for (the same one sent
// again, as they were told nothing went) is neither signed nor queued
// (ErrPQRefusedMayHaveRun, R12); then the refused one shows as made, and
// isn't paid again (H1, M19).
func TestPQRelayRefusedButRun(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	r := newFakeRelayer(t, n, "r")
	r.set("runOnce400")
	useRelayers(w, r)
	_, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if !errors.Is(err, ErrPQNoRelayerNow) || ErrorCode(err) != "pq.err.noRelayerNow" {
		t.Fatalf("every service refused: %v (%s)", err, ErrorCode(err))
	}
	if in, q := intentsOf(t, w, v.ID); len(in) != 0 || len(q) != 0 {
		t.Fatalf("a refused payment shows: %+v %+v", in, q)
	}
	minePool(t, n) // what the service ran all the same
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("the service didn't run it")
	}
	good := newFakeRelayer(t, n, "good")
	useRelayers(w, r, good)
	// Before the engine has looked: the user, told nothing was sent, sends
	// it again. Neither signed past the nonce nor queued behind it, where
	// it would be paid twice
	_, err = w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	isErr(t, "sent again past a refused payment that ran", err, ErrPQRefusedMayHaveRun, "pq.err.refusedMayHaveRun")
	if _, q := intentsOf(t, w, v.ID); len(q) != 0 {
		t.Fatalf("queued: %+v", q)
	}
	if len(good.taken()) != 0 || len(poolTxs(n)) != 0 {
		t.Fatal("something went out")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	// Now shown as made; another payment goes as any would
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentMined || in[0].Foreign || in[0].Calls[0].To != bob.Hex() {
		t.Fatalf("the refused payment that ran: %+v", in)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword); err != nil || res.Queued || res.Nonce != 1 {
		t.Fatalf("the next payment: %+v, %v", res, err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 || balanceOf(t, n, carol.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatalf("paid bob %s, carol %s", balanceOf(t, n, bob.Hex()), balanceOf(t, n, carol.Hex()))
	}
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 2 || in[1].Nonce != 0 || in[1].Foreign || len(in[1].Calls) != 1 || in[1].Calls[0].To != bob.Hex() {
		t.Fatalf("the refused payment that ran isn't shown as made: %+v", in)
	}
}

// notMadeEvents collects the payment-not-made events w tells.
func notMadeEvents(w *Wallet) func() []BackgroundEvent {
	events := make(chan BackgroundEvent, 8)
	w.SetBackgroundEmitter(func(e BackgroundEvent) {
		if e.Kind == EventPaymentNotMade {
			events <- e
		}
	})
	return func() []BackgroundEvent {
		var out []BackgroundEvent
		for {
			select {
			case e := <-events:
				out = append(out, e)
			default:
				return out
			}
		}
	}
}

// TestPQRefusedWinnerSentAgainAtItsNonce: a relay service refuses a
// payment and holds it; the user, told nothing was sent, sends it again,
// which is signed at the same nonce. The refused one runs: once final,
// the payment shows as made, nothing as not made, the app isn't told it
// was replaced, and it's paid once (R47).
func TestPQRefusedWinnerSentAgainAtItsNonce(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	told := notMadeEvents(w)
	hold := newFakeRelayer(t, n, "hold")
	hold.set("hold400")
	useRelayers(w, hold)
	_, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	isErr(t, "every service refused", err, ErrPQNoRelayerNow, "pq.err.noRelayerNow")
	hole := newFakeRelayer(t, n, "hole")
	hole.set("blackhole")
	useRelayers(w, hole)
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || res.Queued || res.Nonce != 0 {
		t.Fatalf("sent again: %+v, %v", res, err)
	}
	hold.release()
	if rs := minePool(t, n); len(rs) != 1 || rs[0].Status != 1 {
		t.Fatal("the refused payment didn't run")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	refreshFinal(t, w, n)
	in, q := intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].State != IntentFinal || in[0].Foreign || len(in[0].Calls) != 1 || in[0].Calls[0].To != bob.Hex() ||
		len(in[0].NotMade) != 0 || len(q) != 0 {
		t.Fatalf("the payment made shows as not made: %+v, queue %+v", in, q)
	}
	if e := told(); len(e) != 0 {
		t.Fatalf("told it was replaced: %+v", e)
	}
	refreshFinal(t, w, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 || len(poolTxs(n)) != 0 {
		t.Fatalf("paid bob %s", balanceOf(t, n, bob.Hex()))
	}
}

// TestPQRefusedThenAnotherAtItsNonce: a relay service refuses a payment
// and holds it; the user sends another, signed at the same nonce, then
// the first again. While the refused one may still run, that isn't
// queued behind the other, where it would be paid twice (R48). The
// refused one runs: it's paid once, and the other shows as not made.
func TestPQRefusedThenAnotherAtItsNonce(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	told := notMadeEvents(w)
	hold := newFakeRelayer(t, n, "hold")
	hold.set("hold400")
	useRelayers(w, hold)
	_, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	isErr(t, "every service refused", err, ErrPQNoRelayerNow, "pq.err.noRelayerNow")
	hole := newFakeRelayer(t, n, "hole")
	hole.set("blackhole")
	useRelayers(w, hole)
	res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || res.Queued || res.Nonce != 0 {
		t.Fatalf("another payment: %+v, %v", res, err)
	}
	good := newFakeRelayer(t, n, "good")
	useRelayers(w, hole, good)
	_, err = w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	isErr(t, "queued behind a refused payment that may run", err, ErrPQRefusedMayHaveRun, "pq.err.refusedMayHaveRun")
	if _, q := intentsOf(t, w, v.ID); len(q) != 0 {
		t.Fatalf("queued: %+v", q)
	}
	// Nor is any other: the wallet can't tell one sent again from another
	if res, err := w.PQSend(v.ID, dave.Hex(), lax(1, 10).String(), "", testPassword); !errors.Is(err, ErrPQRefusedMayHaveRun) {
		t.Fatalf("queued behind it: %+v, %v", res, err)
	}
	hold.release()
	if rs := minePool(t, n); len(rs) != 1 || rs[0].Status != 1 {
		t.Fatal("the refused payment didn't run")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	refreshFinal(t, w, n)
	refreshFinal(t, w, n)
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 || balanceOf(t, n, carol.Hex()).Sign() != 0 || len(good.taken()) != 0 {
		t.Fatalf("paid bob %s, carol %s", balanceOf(t, n, bob.Hex()), balanceOf(t, n, carol.Hex()))
	}
	in, q := intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].State != IntentFinal || in[0].Calls[0].To != bob.Hex() || len(in[0].NotMade) != 1 ||
		in[0].NotMade[0].To != carol.Hex() || len(q) != 0 {
		t.Fatalf("intents %+v, queue %+v", in, q)
	}
	if e := told(); len(e) != 1 || e[0].Reason != NotMadeReplaced || len(e[0].Calls) != 1 || e[0].Calls[0].To != carol.Hex() {
		t.Fatalf("told %+v", e)
	}
	// Settled: a payment goes as any would
	if res, err := w.PQSend(v.ID, dave.Hex(), lax(1, 10).String(), "", testPassword); err != nil || res.Queued || res.Nonce != 1 {
		t.Fatalf("after: %+v, %v", res, err)
	}
}

// TestPQForeignWinner: an intent the wallet didn't sign here using a
// payment's nonce leaves the payment shown as not made (M22).
func TestPQForeignWinner(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	// As though another computer's intent ran there: the record names
	// another digest
	editIntents(t, w, func(list []intentRecord) { list[0].Variants[0].Digest = util.Hash{0xfe} })
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 1 || !in[0].Foreign || in[0].Success || in[0].State != IntentMined || in[0].Calls[0].To != bob.Hex() {
		t.Fatalf("not shown as another intent's: %+v", in)
	}
}

// TestPQRelayedRevertHandedOff: a service's transaction that reverts in
// a block (half the gas reserved) leaves the nonce unused: the payment is
// handed to the next service on the next look, not after its deadline
// (M5).
func TestPQRelayedRevertHandedOff(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	bad := newFakeRelayer(t, n, "bad")
	bad.set("lowGasLater")
	good := newFakeRelayer(t, n, "good")
	useRelayers(w, bad, good)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if len(bad.taken()) != 1 || len(good.taken()) != 0 {
		t.Fatal("not with the first service")
	}
	waitPool(t, func() int { return len(poolTxs(n)) }, 1)
	if rs := minePool(t, n); len(rs) != 1 || rs[0].Status != 0 {
		t.Fatal("the short transaction didn't revert")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if got := good.taken(); len(got) != 1 || got[0].Intent.Nonce.Sign() != 0 {
		t.Fatal("not handed to the next service at once")
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid")
	}
}

// TestPQUnansweredHandedOff: a service that doesn't answer may hold the
// payment: it's kept, and handed on once its quote is over (L8).
func TestPQUnansweredHandedOff(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	slow := newFakeRelayer(t, n, "slow")
	slow.set("blackhole")
	good := newFakeRelayer(t, n, "good")
	useRelayers(w, slow, good)
	// The slow service's submit times out
	w.SetRelayHTTP(func(u, account string) *http.Client {
		if account != strings.ToLower(v.Address) {
			t.Errorf("reached for %s, not the account", account)
		}
		if u == slow.srv.URL {
			return &http.Client{Transport: timeoutOnSubmit{}}
		}
		return &http.Client{Timeout: 30 * time.Second}
	})
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || res.Queued {
		t.Fatalf("PQSend = %+v, %v", res, err)
	}
	if len(good.taken()) != 1 {
		t.Fatal("the next service wasn't asked")
	}
	// Only the slow service had it: an open intent's no-hash offer
	w2, n2, v2, _ := relayedPQ(t)
	slow2 := newFakeRelayer(t, n2, "slow")
	good2 := newFakeRelayer(t, n2, "good")
	useRelayers(w2, slow2)
	w2.SetRelayHTTP(func(u, _ string) *http.Client { return &http.Client{Transport: timeoutOnSubmit{}} })
	if res, err := w2.PQSend(v2.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil || res.Queued {
		t.Fatalf("PQSend = %+v, %v", res, err)
	}
	if in, _ := intentsOf(t, w2, v2.ID); len(in) != 1 || in[0].State != IntentPending {
		t.Fatalf("not kept waiting: %+v", in)
	}
	useRelayers(w2, slow2, good2)
	w2.SetRelayHTTP(func(string, string) *http.Client { return &http.Client{Timeout: 30 * time.Second} })
	if err := w2.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(good2.taken()) != 0 {
		t.Fatal("handed on before its time")
	}
	editIntents(t, w2, func(list []intentRecord) {
		for i := range list[0].Variants {
			list[0].Variants[i].Signed -= int64(relayNoHashGrace/time.Second) + 1
			list[0].Variants[i].QuoteValidUntil = 0
		}
	})
	if err := w2.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(good2.taken()) != 1 {
		t.Fatal("not handed on once its time was up")
	}
	minePool(t, n2)
	if balanceOf(t, n2, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid exactly once")
	}
}

// timeoutOnSubmit answers quotes and statuses by the default transport,
// and times out a submit.
type timeoutOnSubmit struct{}

func (timeoutOnSubmit) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/v1/submit") {
		return nil, errors.New("timeout awaiting response headers")
	}
	return http.DefaultTransport.RoundTrip(r)
}

// TestPQQuoteRelayed: with the fee reserve off, the quote is through a
// relay service at the most fee one may ask, and Max goes out (M3).
func TestPQQuoteRelayed(t *testing.T) {
	w, n, v, rec := relayedPQ(t)
	if q, err := w.PQQuote(v.ID, bob.Hex(), "1"); err != nil || !q.NoRoute {
		t.Fatalf("no relay service: %+v, %v", q, err)
	}
	r := newFakeRelayer(t, n, "r")
	useRelayers(w, r)
	q, err := w.PQQuote(v.ID, bob.Hex(), "1")
	if err != nil || !q.Relayed || q.NoRoute {
		t.Fatalf("quote %+v, %v", q, err)
	}
	if _, err := w.PQSend(v.ID, bob.Hex(), q.MaxValueWei, q.MaxFeeWei, testPassword); err != nil {
		t.Fatalf("send max through a relay service: %v", err)
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).String() != q.MaxValueWei {
		t.Fatal("bob wasn't paid the max")
	}
	if balanceOf(t, n, rec.Address).Sign() < 0 {
		t.Fatal("overdrawn")
	}
}

// TestPQQuoteCommitted: the quote takes what waits and what's queued off
// what can be sent; a queued payment beyond it is refused, one within it
// goes out; a reviewed fee below what it now costs is refused (M4, M15).
func TestPQQuoteCommitted(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 1).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	q, err := w.PQQuote(v.ID, carol.Hex(), "1")
	if err != nil {
		t.Fatal(err)
	}
	committed, _ := new(big.Int).SetString(q.CommittedWei, 10)
	max, _ := new(big.Int).SetString(q.MaxValueWei, 10)
	bal, _ := new(big.Int).SetString(q.BalanceWei, 10)
	if !q.Queued || committed.Cmp(lax(1, 1)) <= 0 || new(big.Int).Add(max, committed).Cmp(bal) >= 0 {
		t.Fatalf("quote %+v", q)
	}
	over := new(big.Int).Add(max, big.NewInt(1))
	if _, err := w.PQSend(v.ID, carol.Hex(), over.String(), "", testPassword); !errors.Is(err, ErrPQNoFunds) {
		t.Fatalf("queued beyond what's left: %v", err)
	}
	if _, err := w.PQSend(v.ID, carol.Hex(), max.String(), "1", testPassword); !errors.Is(err, ErrPQPriceChanged) || ErrorCode(err) != "pq.err.priceChanged" {
		t.Fatalf("a fee above what was reviewed: %v", err)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), max.String(), q.MaxFeeWei, testPassword); err != nil || !res.Queued {
		t.Fatalf("queued max: %+v, %v", res, err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if balanceOf(t, n, carol.Hex()).Cmp(max) != 0 {
		t.Fatalf("carol paid %s, want %s", balanceOf(t, n, carol.Hex()), max)
	}
}

// TestPQQueueStuck: a queued payment the account can't pay is marked so
// and stays; those after it that it can go out (M4).
func TestPQQueueStuck(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	// Queued by an earlier version, which checked nothing
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Queue = append(s.Accounts[0].Queue,
			pqQueued{ID: "huge", To: carol.Hex(), ValueWei: lax(1000, 1).String()},
			pqQueued{ID: "small", To: dave.Hex(), ValueWei: lax(1, 10).String()})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	_, q := intentsOf(t, w, v.ID)
	if len(q) != 1 || q[0].ID != "huge" || q[0].Stuck != StuckNoFunds {
		t.Fatalf("queue %+v", q)
	}
	minePool(t, n)
	if balanceOf(t, n, dave.Hex()).Cmp(lax(1, 10)) != 0 || balanceOf(t, n, carol.Hex()).Sign() != 0 {
		t.Fatal("the payment it can pay didn't go out alone")
	}
}

// TestPQDrainEvidence: the gas key's transactions another computer sent
// through the account are accounted for on chain, not a drain; one that
// ran nothing of the account is, shown with why, until the user trusts
// the fee reserve again (M23).
func TestPQDrainEvidence(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	// As though carol's payment was signed on another computer
	w.pq.mu.Lock()
	list, _ := w.loadIntentsLocked()
	var kept []intentRecord
	for _, r := range list {
		if r.Nonce != 1 {
			kept = append(kept, r)
		}
	}
	if err := w.saveIntentsLocked(kept); err != nil {
		t.Fatal(err)
	}
	w.pq.mu.Unlock()
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if recs, _ := w.pqAccounts(); recs[0].Drained || recs[0].GasNonceKnown == 0 {
		t.Fatalf("another computer's payment taken for a drain: %+v", recs[0])
	}
	// Something that ran nothing of the account
	st, _ := n.BC.StateAt(n.Head().Root())
	gasKey := util.HexToAddress(rec.GasKey)
	n.Mine(gasKeyTx(t, st.GetNonce(gasKey), util.Address{0xee}, big.NewInt(1), big.NewInt(1e9)))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	views, err := w.PQAccounts()
	if err != nil {
		t.Fatal(err)
	}
	if !views[0].Drained || views[0].DrainReason != DrainUnexpected {
		t.Fatalf("the drain isn't shown: %+v", views[0])
	}
	if err := w.PQTrustFeeReserve(v.ID); err != nil {
		t.Fatal(err)
	}
	if views, _ := w.PQAccounts(); views[0].Drained {
		t.Fatal("still drained once trusted")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if recs, _ := w.pqAccounts(); recs[0].Drained {
		t.Fatal("what was trusted counts as a drain again")
	}
	sent, err := w.PQSend(v.ID, dave.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	if pool := poolTxs(n); len(pool) != 1 || pool[0].Hash().Hex() != sent.Hash {
		t.Fatal("not through the fee reserve once trusted")
	}
}

// TestPQSpeedUpRules: no speed-up over a newer cancel a relay service
// holds (L6); none above the node's own bump rule (L4).
func TestPQSpeedUpRules(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	r := newFakeRelayer(t, n, "r")
	r.set("blackhole")
	useRelayers(w, r)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	// With a bump of 30% the pool wants more than the payment's limit
	bump := uint64(30)
	w.node.cfg.cfg.TxPoolPriceBump = &bump
	if in, _ := intentsOf(t, w, v.ID); in[0].CanSpeedUp {
		t.Fatal("a speed-up above the payment's limit offered")
	}
	if _, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword); !errors.Is(err, ErrPQBumpTooHigh) {
		t.Fatalf("a speed-up with a 30%% bump: %v", err)
	}
	w.node.cfg.cfg.TxPoolPriceBump = nil
	// The fee reserve off: the cancel goes through the relay service
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Settings.FeeReserve = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQCancel(v.ID, sent.Nonce, "", testPassword); err != nil {
		t.Fatal(err)
	}
	if got := r.taken(); len(got) != 1 || len(got[0].Intent.Calls) != 0 {
		t.Fatal("the cancel didn't go through the relay service")
	}
	if in, _ := intentsOf(t, w, v.ID); in[0].CanSpeedUp || !in[0].Cancelling {
		t.Fatalf("a speed-up over the cancel offered: %+v", in[0])
	}
	if _, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword); !errors.Is(err, ErrPQNotWaiting) {
		t.Fatalf("a speed-up over the cancel: %v", err)
	}
}

// TestRelayerClientFailsClosed: with no way set up to reach relay
// services, none is reached; one the app leaves out (an onion service
// while Tor is off) is skipped (I6, I10).
func TestRelayerClientFailsClosed(t *testing.T) {
	saved := relayHTTPForTests
	relayHTTPForTests = nil
	defer func() { relayHTTPForTests = saved }()
	w := &Wallet{}
	if _, err := w.relayerClient("https://r.example", "0xA"); !errors.Is(err, errRelayUnreachable) {
		t.Fatalf("no client set up: %v", err)
	}
	var got string
	w.SetRelayHTTP(func(u, account string) *http.Client {
		got = account
		if strings.Contains(u, ".onion") {
			return nil
		}
		return &http.Client{}
	})
	if _, err := w.relayerClient("http://x.onion", "0xA"); !errors.Is(err, errRelayUnreachable) {
		t.Fatalf("an onion service left out: %v", err)
	}
	if c, err := w.relayerClient("https://r.example", "0xAB"); err != nil || c == nil || got != "0xab" {
		t.Fatalf("a service set up: %v, account %q", err, got)
	}
}

// TestKeptQueueSkipsRefused: what a refused variant carries is still
// queued, unless it's what ran; a record of only refused variants
// doesn't wait (H1).
func TestKeptQueueSkipsRefused(t *testing.T) {
	a := &pqAccount{Queue: []pqQueued{{ID: "q1"}, {ID: "q2"}}}
	refused := intentVariant{Digest: util.Hash{1}, Refused: true, QueueIDs: []string{"q1"}}
	live := intentVariant{Digest: util.Hash{2}, QueueIDs: []string{"q2"}}
	intents := []intentRecord{{Nonce: 0, State: IntentPending, Variants: []intentVariant{refused}}}
	if got := waitingQueue(a, intents); len(got) != 2 {
		t.Fatalf("a refused variant took its payments out of the queue: %+v", got)
	}
	if waiting, _ := sendState(intents); waiting {
		t.Fatal("only refused variants wait")
	}
	intents[0].State, intents[0].Winner = IntentMined, refused.Digest
	if got := waitingQueue(a, intents); len(got) != 1 || got[0].ID != "q2" {
		t.Fatalf("what a refused variant that ran paid is queued again: %+v", got)
	}
	intents = append(intents, intentRecord{Nonce: 1, State: IntentPending, Variants: []intentVariant{live}})
	if waiting, _ := sendState(intents); !waiting {
		t.Fatal("a live variant doesn't wait")
	}
}

// TestRefusedMayRun: what holds a payment back from being queued behind,
// or signed past, a nonce while a variant relay services refused may
// still run there (R48): a record waiting for its block, or in one not
// yet final that a reorganisation can take away (R73), with a refused
// variant making a payment none of its live ones makes as many times,
// call by call. A refused hand-off of the payment still waiting holds
// nothing back, nor does a refused cancel (R66), a refused variant whose
// payments a live one makes among others, or a winner that was refused.
func TestRefusedMayRun(t *testing.T) {
	call := func(to util.Address, wei string) intentCall { return intentCall{Target: to.Hex(), Value: wei} }
	gasKey := util.Address{0x9a}.Hex()
	bobPay := intentVariant{Digest: util.Hash{1}, Calls: []intentCall{call(bob, "1")}, QueueIDs: []string{"b"}}
	bobRefused := intentVariant{Digest: util.Hash{2}, Calls: []intentCall{call(bob, "1")}, Refused: true}
	// The same payment with a top-up beside it: the same payments
	bobTopUp := intentVariant{Digest: util.Hash{3}, Calls: []intentCall{call(bob, "1"), call(util.Address{0x9a}, "7")}, TopUpTo: gasKey}
	carolPay := intentVariant{Digest: util.Hash{4}, Calls: []intentCall{call(carol, "2")}}
	cancelRefused := intentVariant{Digest: util.Hash{5}, Cancel: true, Refused: true}
	bobCarol := intentVariant{Digest: util.Hash{6}, Calls: []intentCall{call(carol, "2"), call(bob, "1")}}
	bobTwiceRefused := intentVariant{Digest: util.Hash{7}, Calls: []intentCall{call(bob, "1"), call(bob, "1")}, Refused: true}
	for _, tc := range []struct {
		name string
		r    intentRecord
		want bool
	}{
		{"refused alone", intentRecord{State: IntentPending, Variants: []intentVariant{bobRefused}}, true},
		{"refused, another payment live", intentRecord{State: IntentPending, Variants: []intentVariant{bobRefused, carolPay}}, true},
		{"a refused hand-off", intentRecord{State: IntentPending, Variants: []intentVariant{bobTopUp, bobRefused}}, false},
		{"a refused hand-off, queued", intentRecord{State: IntentPending, Variants: []intentVariant{bobPay, bobRefused}}, false},
		{"nothing refused", intentRecord{State: IntentPending, Variants: []intentVariant{bobPay, carolPay}}, false},
		{"refused, in a block", intentRecord{State: IntentMined, Winner: bobRefused.Digest, Variants: []intentVariant{bobRefused, carolPay}}, false},
		{"refused, another in a block not final", intentRecord{State: IntentMined, Winner: carolPay.Digest, Variants: []intentVariant{bobRefused, carolPay}}, true},
		{"refused, another in a final block", intentRecord{State: IntentFinal, Winner: carolPay.Digest, Variants: []intentVariant{bobRefused, carolPay}}, false},
		{"refused, the same payment in a block", intentRecord{State: IntentMined, Winner: bobPay.Digest, Variants: []intentVariant{bobPay, bobRefused}}, false},
		{"refused, an intent not ours in a block", intentRecord{State: IntentMined, Winner: util.Hash{0xfe}, Foreign: true, Variants: []intentVariant{bobRefused}}, true},
		{"refused, expired", intentRecord{State: IntentExpired, Variants: []intentVariant{bobRefused, carolPay}}, false},
		{"a refused cancel", intentRecord{State: IntentPending, Variants: []intentVariant{bobPay, cancelRefused}}, false},
		{"a refused cancel alone", intentRecord{State: IntentPending, Variants: []intentVariant{cancelRefused}}, false},
		{"refused, live among others", intentRecord{State: IntentPending, Variants: []intentVariant{bobRefused, bobCarol}}, false},
		{"refused, live among others, in a block", intentRecord{State: IntentMined, Winner: bobCarol.Digest, Variants: []intentVariant{bobRefused, bobCarol}}, false},
		{"refused twice, live once", intentRecord{State: IntentPending, Variants: []intentVariant{bobTwiceRefused, bobCarol}}, true},
		{"refused, a refused winner paying it", intentRecord{State: IntentMined, Winner: bobRefused.Digest, Variants: []intentVariant{bobRefused, {Digest: util.Hash{8}, Calls: []intentCall{call(bob, "1")}, Refused: true}}}, false},
		{"refused, a refused winner paying another", intentRecord{State: IntentMined, Winner: bobRefused.Digest, Variants: []intentVariant{bobRefused, {Digest: util.Hash{8}, Calls: []intentCall{call(carol, "2")}, Refused: true}}}, true},
	} {
		if got := refusedMayRun([]intentRecord{{State: IntentFinal, Variants: []intentVariant{carolPay}}, tc.r}); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestRefusedHolds: when a payment asked for now is refused for a refused
// variant that may still run (R76, as PQSend has it): queued behind a
// waiting nonce with one; signed at the next nonce past a refused-only
// record below it (R12), or past a block not yet final that holds one
// (R73); never at the nonce of a refused-only record, where only one of
// the two can run. And which queued payments wait for such a block.
func TestRefusedHolds(t *testing.T) {
	call := func(to util.Address, wei string) intentCall { return intentCall{Target: to.Hex(), Value: wei} }
	bobRefused := intentVariant{Digest: util.Hash{2}, Calls: []intentCall{call(bob, "1")}, Refused: true, QueueIDs: []string{"b"}}
	carolPay := intentVariant{Digest: util.Hash{4}, Calls: []intentCall{call(carol, "2")}, QueueIDs: []string{"c"}}
	for _, tc := range []struct {
		name  string
		in    []intentRecord
		nonce uint64
		want  bool
	}{
		{"refused alone at the nonce", []intentRecord{{Nonce: 3, State: IntentPending, Variants: []intentVariant{bobRefused}}}, 3, false},
		{"refused alone below the nonce", []intentRecord{{Nonce: 3, State: IntentPending, Variants: []intentVariant{bobRefused}}}, 4, true},
		{"refused beside a waiting payment", []intentRecord{{Nonce: 3, State: IntentPending, Variants: []intentVariant{bobRefused, carolPay}}}, 3, true},
		{"refused, another's block not final", []intentRecord{{Nonce: 3, State: IntentMined, Winner: carolPay.Digest, Variants: []intentVariant{bobRefused, carolPay}}}, 4, true},
		{"refused, another's block final", []intentRecord{{Nonce: 3, State: IntentFinal, Winner: carolPay.Digest, Variants: []intentVariant{bobRefused, carolPay}}}, 4, false},
		{"nothing refused", []intentRecord{{Nonce: 3, State: IntentMined, Winner: carolPay.Digest, Variants: []intentVariant{carolPay}}}, 4, false},
	} {
		if got := refusedHolds(tc.in, tc.nonce); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
	mined := []intentRecord{{Nonce: 3, State: IntentMined, Winner: carolPay.Digest, Variants: []intentVariant{bobRefused, carolPay}}}
	if held := refusedHeldIDs(mined); len(held) != 1 || !held["b"] {
		t.Fatalf("held in a block not final: %v", held)
	}
	for _, state := range []string{IntentPending, IntentFinal, IntentExpired} {
		r := mined[0]
		r.State = state
		if held := refusedHeldIDs([]intentRecord{r}); len(held) != 0 {
			t.Errorf("%s: held %v", state, held)
		}
	}
	r := mined[0]
	r.Winner = bobRefused.Digest
	if held := refusedHeldIDs([]intentRecord{r}); len(held) != 0 {
		t.Errorf("the refused one ran: held %v", held)
	}
}

// TestRecordKeepsReplacedHashes: a speed-up keeps the transactions it
// replaced, any of which may be in a block (L5).
func TestRecordKeepsReplacedHashes(t *testing.T) {
	w, _ := pqWallet(t)
	v := intentVariant{Digest: util.Hash{1}, Route: "A", Raw: []byte{1}, TxHash: "0x01"}
	if err := w.recordIntent("0xabc", 0, v); err != nil {
		t.Fatal(err)
	}
	v.Raw, v.TxHash = []byte{2}, "0x02"
	if err := w.recordIntent("0xabc", 0, v); err != nil {
		t.Fatal(err)
	}
	in, _ := w.intentsOf("0xabc")
	if len(in) != 1 || in[0].Variants[0].TxHash != "0x02" || len(in[0].Variants[0].PrevTxHashes) != 1 || in[0].Variants[0].PrevTxHashes[0] != "0x01" {
		t.Fatalf("kept %+v", in)
	}
}

// takeGasNonce mines another transaction from the gas key at the nonce of
// the payment's waiting transaction, as someone holding its key would.
func takeGasNonce(t *testing.T, n *berlintest.Node, rec pqAccount) {
	t.Helper()
	pool := poolTxs(n)
	if len(pool) != 1 {
		t.Fatal("no payment waits")
	}
	n.Mine(gasKeyTx(t, pool[0].Nonce(), util.HexToAddress(rec.GasKey), new(big.Int), new(big.Int).Mul(pool[0].GasPrice(), big.NewInt(2))))
	waitPool(t, func() int { return len(poolTxs(n)) }, 0)
}

// TestPQGasNonceTakenRules: a payment whose gas-key transaction another
// took the place of isn't offered a speed-up, and one asked for says why
// (L58); one whose deadline is behind the chain isn't signed again (L59).
func TestPQGasNonceTakenRules(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	r := newFakeRelayer(t, n, "r")
	useRelayers(w, r)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	takeGasNonce(t, n, rec)
	if in, _ := intentsOf(t, w, v.ID); in[0].State != IntentPending || in[0].CanSpeedUp || in[0].BumpReserve {
		t.Fatalf("a speed-up offered: %+v", in[0])
	}
	if _, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword); !errors.Is(err, ErrPQGasNonceTaken) || ErrorCode(err) != "pq.err.gasNonceTaken" {
		t.Fatalf("speed-up after the gas-key nonce was taken: %v", err)
	}
	// Its deadline behind the chain: it lapses, not signed anew, and a
	// speed-up asked for says so (L-f)
	editIntents(t, w, func(list []intentRecord) {
		for i := range list[0].Variants {
			list[0].Variants[i].Deadline = n.Head().Time() - 1
		}
	})
	if _, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword); !errors.Is(err, ErrPQGasNonceLapsed) || ErrorCode(err) != "pq.err.gasNonceLapsed" {
		t.Fatalf("speed-up of a lapsed payment: %v", err)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(r.taken()) != 0 || len(poolTxs(n)) != 0 {
		t.Fatal("a payment past its deadline was signed again")
	}
	if recs, _ := w.pqAccounts(); !recs[0].Drained || recs[0].DrainReason != DrainTakenOver {
		t.Fatalf("the taken nonce isn't a drain: %+v", recs[0])
	}
}

// TestPQRefusedCancelQueues (R66): a cancel every relay service refused
// pays nothing, so it holds nothing back: while the payment it was to
// cancel still waits, a new payment is queued behind it, as any is, and
// the quote says it would be.
func TestPQRefusedCancelQueues(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	r := newFakeRelayer(t, n, "r")
	r.set("blackhole")
	useRelayers(w, r)
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || res.Queued {
		t.Fatalf("PQSend = %+v, %v", res, err)
	}
	r.set("refuse")
	if _, err := w.PQCancel(v.ID, res.Nonce, "", testPassword); err == nil {
		t.Fatal("a cancel every service refused went")
	}
	list, err := w.intentsOf(v.Address)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || len(list[0].Variants) < 2 || len(liveVariants(list[0])) != 1 {
		t.Fatalf("not one payment kept with its refused cancels: %d records", len(list))
	}
	for _, v := range list[0].Variants[1:] {
		if !v.Cancel || !v.Refused {
			t.Fatalf("not a refused cancel: cancel %v, refused %v", v.Cancel, v.Refused)
		}
	}
	q, err := w.PQQuote(v.ID, carol.Hex(), lax(1, 10).String())
	if err != nil || q.RefusedMayRun || !q.Queued {
		t.Fatalf("quoted: %+v, %v", q, err)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("behind a refused cancel: %+v, %v", res, err)
	}
	if _, q := intentsOf(t, w, v.ID); len(q) != 1 || q[0].To != carol.Hex() {
		t.Fatalf("queue %+v", q)
	}
}

// TestPQRefusedHeldUntilFinal (R73, R76): a variant a relay service
// refused may still run at its nonce while another payment's block there
// isn't final, as a reorganisation can take that block away. Until it's
// final, no payment is signed past it (the quote says so), nor are the
// queued payments the refused one carries; once it is, they go, each
// paid once.
func TestPQRefusedHeldUntilFinal(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	sent, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	// Beside it at its nonce, a variant a relay service refused, paying a
	// queued payment to bob, as a payment sent again at the nonce leaves
	editIntents(t, w, func(list []intentRecord) {
		list[0].Variants = append(list[0].Variants, intentVariant{
			Digest: util.Hash{0xbb}, Route: "B", Deadline: list[0].Variants[0].Deadline, Refused: true,
			Calls: []intentCall{{Target: bob.Hex(), Value: lax(1, 10).String()}}, QueueIDs: []string{"toBob"},
		})
	})
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Queue = []pqQueued{{ID: "toBob", To: bob.Hex(), ValueWei: lax(1, 10).String()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].Nonce != sent.Nonce || in[0].State != IntentMined {
		t.Fatalf("intents %+v", in)
	}
	q, err := w.PQQuote(v.ID, dave.Hex(), lax(1, 10).String())
	if err != nil || !q.RefusedMayRun {
		t.Fatalf("the quote doesn't say it would be refused: %+v, %v", q, err)
	}
	_, err = w.PQSend(v.ID, dave.Hex(), lax(1, 10).String(), "", testPassword)
	isErr(t, "signed past a block not final with a refused variant", err, ErrPQRefusedMayHaveRun, "pq.err.refusedMayHaveRun")
	// A marker from an earlier pass doesn't stay on a held payment
	w.pq.stuck.set([]string{"toBob"}, StuckWouldFail)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(poolTxs(n)) != 0 {
		t.Fatal("the refused one's queued payment went before its nonce was final")
	}
	if why := w.pq.stuck.get("toBob"); why != "" {
		t.Fatalf("a held payment marked %q", why)
	}
	if _, q := intentsOf(t, w, v.ID); len(q) != 1 || q[0].ID != "toBob" {
		t.Fatalf("queue %+v", q)
	}
	refreshFinal(t, w, n)
	if len(poolTxs(n)) != 1 {
		t.Fatal("the queued payment didn't go once the nonce was final")
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 || balanceOf(t, n, carol.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatalf("paid bob %s, carol %s", balanceOf(t, n, bob.Hex()), balanceOf(t, n, carol.Hex()))
	}
	in, q2 := intentsOf(t, w, v.ID)
	if len(q2) != 0 || len(in) != 2 || len(in[1].NotMade) != 0 {
		t.Fatalf("intents %+v, queue %+v", in, q2)
	}
	q, err = w.PQQuote(v.ID, dave.Hex(), lax(1, 10).String())
	if err != nil || q.RefusedMayRun {
		t.Fatalf("still said refused: %+v, %v", q, err)
	}
}
