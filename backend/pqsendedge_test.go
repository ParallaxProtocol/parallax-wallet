// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// payTwice runs the engine and mines twice: what a payment that waits
// and the one queued behind it need to be paid.
func payTwice(t *testing.T, w *Wallet, n *berlintest.Node) {
	t.Helper()
	for range 2 {
		if err := w.PQRefresh(testPassword); err != nil {
			t.Fatal(err)
		}
		minePool(t, n)
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
}

// TestPQSendCutOffAtTheRelay: the wallet locks while a relay service holds
// the submit, which it sent. The payment was kept: PQSend says it may be
// out (Unsure), not that it failed, so the user doesn't send it again; the
// next payment waits behind it, and each is paid once (N1).
func TestPQSendCutOffAtTheRelay(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	r := newFakeRelayer(t, n, "r")
	took := make(chan struct{}, 1)
	var hung atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc(pq.PathQuote, r.quote)
	mux.HandleFunc(pq.PathStatus, r.status)
	mux.HandleFunc(pq.PathSubmit, func(rw http.ResponseWriter, req *http.Request) {
		if hung.Swap(true) {
			r.submit(rw, req)
			return
		}
		// It sends the payment, then answers only once the wallet gives up
		r.submit(httptest.NewRecorder(), req)
		took <- struct{}{}
		<-req.Context().Done()
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	w.node.cfg.cfg.PQRelayers = []string{srv.URL}

	type result struct {
		res PQSendResult
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
		done <- result{res, err}
	}()
	select {
	case <-took:
	case <-time.After(time.Minute):
		t.Fatal("the relay service was never handed the payment")
	}
	w.Lock()
	var got result
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the payment went on after the wallet locked")
	}
	if got.err != nil || got.res.Queued || !got.res.Unsure || got.res.Hash != "" || got.res.Nonce != 0 {
		t.Fatalf("cut off at the relay service: %+v, %v (%s)", got.res, got.err, ErrorCode(got.err))
	}
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentPending || in[0].Calls[0].To != bob.Hex() {
		t.Fatalf("not shown waiting: %+v", in)
	}
	// A second payment waits for it, rather than going at the next nonce
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("the next payment: %+v, %v", res, err)
	}
	minePool(t, n)
	payTwice(t, w, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 || balanceOf(t, n, carol.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatalf("paid bob %s, carol %s", balanceOf(t, n, bob.Hex()), balanceOf(t, n, carol.Hex()))
	}
}

// TestPQSendCutOffAtTheNode: the wallet locks as the gas key's transaction,
// kept, goes to the node. PQSend says it may be out; the engine sends it
// again, and the next payment waits behind it: each is paid once (N1).
func TestPQSendCutOffAtTheNode(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	pqBeforeBroadcast = w.Lock
	t.Cleanup(func() { pqBeforeBroadcast = nil })
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	pqBeforeBroadcast = nil
	if err != nil || res.Queued || !res.Unsure || res.Hash != "" || res.Nonce != 0 {
		t.Fatalf("cut off at the node: %+v, %v", res, err)
	}
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("the next payment: %+v, %v", res, err)
	}
	payTwice(t, w, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 || balanceOf(t, n, carol.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatalf("paid bob %s, carol %s", balanceOf(t, n, bob.Hex()), balanceOf(t, n, carol.Hex()))
	}
}

// TestPQSendWaitsOutAnEnginePass: a payment's time starts once it has the
// accounts to itself: an engine pass it waits for, as long as its whole
// time, takes nothing from it (N1).
func TestPQSendWaitsOutAnEnginePass(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	old := pqSendTimeout
	pqSendTimeout = 10 * time.Second
	t.Cleanup(func() { pqSendTimeout = old })
	w.pq.opMu.Lock()
	go func() {
		time.Sleep(pqSendTimeout)
		w.pq.opMu.Unlock()
	}()
	res, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || res.Queued || res.Hash == "" {
		t.Fatalf("after waiting out a pass: %+v, %v", res, err)
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid")
	}
}

// TestPQLosingVariantNotMade: a payment every relay service refused, one
// of which ran it all the same, and a payment the user then sent at the
// same nonce are in the pool together. The refused one wins: once final,
// the other shows as not made, for the user to send again, and isn't paid
// on its own (N2); the app is told once (R39).
func TestPQLosingVariantNotMade(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	events := make(chan BackgroundEvent, 8)
	w.SetBackgroundEmitter(func(e BackgroundEvent) {
		if e.Kind == EventPaymentNotMade {
			events <- e
		}
	})
	told := func() []BackgroundEvent {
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
	first := newFakeRelayer(t, n, "first")
	first.set("runOnce400")
	useRelayers(w, first)
	if _, err := w.PQSend(v.ID, dave.Hex(), lax(1, 10).String(), "", testPassword); !errors.Is(err, ErrPQNoRelayerNow) {
		t.Fatalf("every service refused: %v", err)
	}
	second := newFakeRelayer(t, n, "second")
	useRelayers(w, second)
	res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil || res.Queued || res.Nonce != 0 {
		t.Fatalf("the second payment: %+v, %v", res, err)
	}
	// Both in the pool; the refused one first
	waitPool(t, func() int { return len(poolTxs(n)) }, 2)
	signer := types.LatestSignerForChainID(big.NewInt(2110))
	pool := poolTxs(n)
	if from, _ := types.Sender(signer, pool[1]); from == first.addr() {
		pool[0], pool[1] = pool[1], pool[0]
	}
	if _, rs := n.Mine(pool...); len(rs) != 2 {
		t.Fatal("not both mined")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	// Mined, not final: nothing is said not made yet
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || len(in[0].NotMade) != 0 {
		t.Fatalf("before final: %+v", in)
	}
	if e := told(); len(e) != 0 {
		t.Fatalf("told before final: %+v", e)
	}
	refreshFinal(t, w, n)
	if e := told(); len(e) != 1 || e[0].Reason != NotMadeReplaced || e[0].Account != v.ID || e[0].Nonce != 0 ||
		len(e[0].Calls) != 1 || e[0].Calls[0].To != carol.Hex() || e[0].Calls[0].ValueWei != lax(1, 10).String() {
		t.Fatalf("told %+v", e)
	}
	in, q := intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].State != IntentFinal || in[0].Foreign || in[0].Calls[0].To != dave.Hex() ||
		len(in[0].NotMade) != 1 || in[0].NotMade[0].To != carol.Hex() || in[0].NotMade[0].ValueWei != lax(1, 10).String() || len(q) != 0 {
		t.Fatalf("the losing payment isn't shown as not made: %+v, queue %+v", in, q)
	}
	refreshFinal(t, w, n)
	if balanceOf(t, n, dave.Hex()).Cmp(lax(1, 10)) != 0 || balanceOf(t, n, carol.Hex()).Sign() != 0 || len(poolTxs(n)) != 0 {
		t.Fatalf("paid dave %s, carol %s", balanceOf(t, n, dave.Hex()), balanceOf(t, n, carol.Hex()))
	}
	if e := told(); len(e) != 0 {
		t.Fatalf("told again: %+v", e)
	}
}

// TestPQExpiredShownAndTold: a payment that expires unmade shows as not
// made, and the app is told once (N6). Should the queue still list it (its
// save after the send lost), it waits in the queue again instead; and once
// it's sent from there in a record of its own, the expired one still
// doesn't show it (R19).
func TestPQExpiredShownAndTold(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	events := make(chan BackgroundEvent, 8)
	w.SetBackgroundEmitter(func(e BackgroundEvent) {
		if e.Kind == EventPaymentNotMade {
			events <- e
		}
	})
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	// Never mined, past its deadline
	deadline := n.Head().Time() + uint64(pq.DeadlinePinned.Seconds())
	for i := range 3 {
		if _, _, err := n.Build(berlintest.Block{Time: deadline + 600*uint64(i+1)}); err != nil {
			t.Fatal(err)
		}
	}
	n.MineEmpty(18)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 1 || in[0].State != IntentExpired || len(in[0].NotMade) != 1 || in[0].NotMade[0].To != bob.Hex() {
		t.Fatalf("not shown as not made: %+v", in)
	}
	// Named apart from any record at its nonce later, which the app puts
	// its not-made payments away by (R3)
	expired := in[0].Record
	if len(expired) != 66 {
		t.Fatalf("record named %q", expired)
	}
	select {
	case e := <-events:
		if e.Account != v.ID || e.Reason != NotMadeExpired || e.Nonce != 0 || len(e.Calls) != 1 || e.Calls[0].To != bob.Hex() || e.Calls[0].ValueWei != lax(1, 10).String() {
			t.Fatalf("told %+v", e)
		}
	default:
		t.Fatal("the app wasn't told")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	select {
	case e := <-events:
		t.Fatalf("told again: %+v", e)
	default:
	}
	// Its queue entry still listed: it waits in the queue again, and isn't
	// shown as not made too
	list, _ := w.intentsOf(rec.Address)
	if len(list[0].Variants[0].QueueIDs) != 1 {
		t.Fatal("the payment carries no queue entry")
	}
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Queue = []pqQueued{{ID: list[0].Variants[0].QueueIDs[0], To: bob.Hex(), ValueWei: lax(1, 10).String()}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	in, q := intentsOf(t, w, v.ID)
	if len(q) != 1 || len(in[0].NotMade) != 0 {
		t.Fatalf("an expired payment back in the queue: %+v, queue %+v", in, q)
	}
	minePool(t, n) // its transaction, past its deadline: it runs nothing
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, q = intentsOf(t, w, v.ID)
	if len(q) != 0 || len(in) != 2 || in[0].State != IntentPending || in[0].Calls[0].To != bob.Hex() ||
		in[1].State != IntentExpired || len(in[1].NotMade) != 0 {
		t.Fatalf("an expired payment sent again from the queue: %+v, queue %+v", in, q)
	}
	// Two records at nonce 0, each by its own name, the expired one's as before
	if in[0].Nonce != in[1].Nonce || in[1].Record != expired || in[0].Record == expired || len(in[0].Record) != 66 {
		t.Fatalf("records at one nonce named %q and %q (expired was %q)", in[0].Record, in[1].Record, expired)
	}
	select {
	case e := <-events:
		t.Fatalf("told of one sent again: %+v", e)
	default:
	}
}

// TestTellNotMadeLocked: what the engine just kept as not made is told
// from what it kept, with no second read of the store, so the wallet
// locking in between doesn't lose the news (R41).
func TestTellNotMadeLocked(t *testing.T) {
	w, _, v, rec := deployedPQ(t)
	var got []BackgroundEvent
	w.SetBackgroundEmitter(func(e BackgroundEvent) { got = append(got, e) })
	w.Lock()
	r := intentRecord{Account: rec.Address, State: IntentExpired, Variants: []intentVariant{{
		Digest: util.Hash{1}, Calls: []intentCall{{Target: bob.Hex(), Value: "5"}}, QueueIDs: []string{"q"},
	}}}
	w.tellNotMade(&rec, []intentRecord{r}, []intentRecord{r}, map[uint64]string{0: NotMadeExpired})
	if len(got) != 1 || got[0].Account != v.ID || got[0].Reason != NotMadeExpired || len(got[0].Calls) != 1 || got[0].Calls[0].ValueWei != "5" {
		t.Fatalf("told %+v", got)
	}
}

// TestUnmadeCalls: what a nonce's records show as not made, and which of
// its queue entries count as sent (N2, N6).
func TestUnmadeCalls(t *testing.T) {
	gasKey := util.Address{0x9a}.Hex()
	call := func(to util.Address, wei string) intentCall { return intentCall{Target: to.Hex(), Value: wei} }
	topUp := call(util.Address{0x9a}, "7")
	pay := intentVariant{Digest: util.Hash{1}, Calls: []intentCall{call(bob, "1"), topUp}, TopUpTo: gasKey, QueueIDs: []string{"b"}}
	merged := intentVariant{Digest: util.Hash{2}, Calls: []intentCall{call(bob, "1"), call(carol, "2")}, TopUpTo: gasKey, QueueIDs: []string{"b", "c"}}
	handedOn := intentVariant{Digest: util.Hash{3}, Calls: []intentCall{call(bob, "1"), call(carol, "2")}, QueueIDs: []string{"b", "c"}}
	cancel := intentVariant{Digest: util.Hash{4}, Cancel: true}
	refused := intentVariant{Digest: util.Hash{5}, Calls: []intentCall{call(dave, "3")}, Refused: true, QueueIDs: []string{"d"}}
	views := func(l []PQCallView) []string {
		var out []string
		for _, c := range l {
			out = append(out, c.To[:6]+":"+c.ValueWei)
		}
		return out
	}
	b, c := bob.Hex()[:6]+":1", carol.Hex()[:6]+":2"
	for _, tc := range []struct {
		name string
		r    intentRecord
		wait map[string]bool
		want []string
		kept []string
	}{
		{"pending", intentRecord{State: IntentPending, Variants: []intentVariant{pay, merged}}, nil, nil, []string{"b", "c"}},
		{"expired", intentRecord{State: IntentExpired, Variants: []intentVariant{pay, merged, handedOn, refused}}, nil, []string{b, c}, nil},
		{"expired, back in the queue", intentRecord{State: IntentExpired, Variants: []intentVariant{merged}}, map[string]bool{"c": true}, []string{b}, nil},
		{"expired as cancelled", intentRecord{State: IntentExpired, Variants: []intentVariant{pay, cancel}}, nil, nil, []string{"b"}},
		{"another of ours won, mined", intentRecord{State: IntentMined, Winner: pay.Digest, Variants: []intentVariant{pay, merged}}, nil, nil, []string{"b", "c"}},
		{"another of ours won, final", intentRecord{State: IntentFinal, Winner: pay.Digest, Variants: []intentVariant{pay, merged, handedOn}}, nil, []string{c}, []string{"b"}},
		{"a refused one won", intentRecord{State: IntentFinal, Winner: refused.Digest, Variants: []intentVariant{refused, pay}}, nil, []string{b}, []string{"d"}},
		{"the cancel won", intentRecord{State: IntentFinal, Winner: cancel.Digest, Variants: []intentVariant{merged, cancel}}, nil, nil, []string{"b", "c"}},
		{"foreign", intentRecord{State: IntentFinal, Winner: util.Hash{9}, Foreign: true, Variants: []intentVariant{merged}}, nil, nil, []string{"b", "c"}},
	} {
		if got := views(unmadeCalls(tc.r, gasKey, tc.wait)); !slices.Equal(got, tc.want) {
			t.Errorf("%s: not made %v, want %v", tc.name, got, tc.want)
		}
		var kept []string
		for id := range keptQueueIDs([]intentRecord{tc.r}) {
			kept = append(kept, id)
		}
		slices.Sort(kept)
		if !slices.Equal(kept, tc.kept) {
			t.Errorf("%s: kept %v, want %v", tc.name, kept, tc.kept)
		}
	}

	// What goes out, or went out, from elsewhere (sentElsewhere): an
	// expired payment back in the queue, or paid from there by a later
	// record at the nonce, isn't not made (R19)
	expired := intentRecord{State: IntentExpired, Variants: []intentVariant{pay}}
	again := intentRecord{State: IntentPending, Variants: []intentVariant{{Digest: util.Hash{6}, Calls: []intentCall{call(bob, "1")}, QueueIDs: []string{"b"}}}}
	a := &pqAccount{GasKey: gasKey}
	if got := views(unmadeCalls(expired, gasKey, sentElsewhere(a, []intentRecord{expired})(expired))); !slices.Equal(got, []string{b}) {
		t.Errorf("expired alone: not made %v", got)
	}
	if got := unmadeCalls(expired, gasKey, sentElsewhere(a, []intentRecord{expired, again})(expired)); len(got) != 0 {
		t.Errorf("paid again by a later record: not made %v", got)
	}
	a.Queue = []pqQueued{{ID: "b"}}
	if got := unmadeCalls(expired, gasKey, sentElsewhere(a, []intentRecord{expired})(expired)); len(got) != 0 {
		t.Errorf("back in the queue: not made %v", got)
	}

	// The record's own winner isn't elsewhere (R47): a payment a relay
	// service refused (bob, entry q1) ran, after the user, told it wasn't
	// sent, asked for it again at the same nonce (q2). The winner made it:
	// nothing is not made, alone or among other records
	a.Queue = nil
	refusedBob := intentVariant{Digest: util.Hash{7}, Calls: []intentCall{call(bob, "1")}, Refused: true, QueueIDs: []string{"q1"}}
	liveBob := intentVariant{Digest: util.Hash{8}, Calls: []intentCall{call(bob, "1"), topUp}, TopUpTo: gasKey, QueueIDs: []string{"q2"}}
	won := intentRecord{State: IntentFinal, Winner: refusedBob.Digest, Variants: []intentVariant{refusedBob, liveBob}}
	later := intentRecord{Nonce: 1, State: IntentPending, Variants: []intentVariant{{Digest: util.Hash{10}, Calls: []intentCall{call(carol, "2")}, QueueIDs: []string{"c"}}}}
	for _, all := range [][]intentRecord{{won}, {won, later}} {
		if got := unmadeCalls(won, gasKey, sentElsewhere(a, all)(won)); len(got) != 0 {
			t.Errorf("a refused winner's payment, sent again at its nonce: not made %v", views(got))
		}
	}
	// A live winner, as the views count: what it paid isn't not made, what
	// only the other carried is
	final := intentRecord{State: IntentFinal, Winner: pay.Digest, Variants: []intentVariant{pay, handedOn}}
	if got := views(unmadeCalls(final, gasKey, sentElsewhere(a, []intentRecord{final})(final))); !slices.Equal(got, []string{c}) {
		t.Errorf("another of ours won, as the views count: not made %v, want %v", got, []string{c})
	}
	// A payment the winner carried that another record carries as well
	// (paid twice, should that ever be) is still paid by the winner; and a
	// loser's that another record carries isn't not made
	twice := intentRecord{State: IntentFinal, Winner: merged.Digest, Variants: []intentVariant{merged, {Digest: util.Hash{11}, Calls: []intentCall{call(dave, "3")}, QueueIDs: []string{"d"}}}}
	other := intentRecord{Nonce: 1, State: IntentPending, Variants: []intentVariant{{Digest: util.Hash{12}, Calls: []intentCall{call(bob, "1"), call(dave, "3")}, QueueIDs: []string{"b", "d"}}}}
	if got := unmadeCalls(twice, gasKey, sentElsewhere(a, []intentRecord{twice, other})(twice)); len(got) != 0 {
		t.Errorf("carried elsewhere too: not made %v", views(got))
	}
}

// TestNotMadeIDs: each payment not made has an ID of its own that stays the
// same as others come off the list (R55): the app puts one away by it, so
// another sent from elsewhere meanwhile must not shift what's put away onto
// the next. Two copies of one payment have two IDs; fewer needed takes the
// last copy's off.
func TestNotMadeIDs(t *testing.T) {
	gasKey := util.Address{0x9a}.Hex()
	call := func(to util.Address, wei string) intentCall { return intentCall{Target: to.Hex(), Value: wei} }
	merged := intentVariant{Digest: util.Hash{2}, Calls: []intentCall{call(bob, "1"), call(carol, "2")}, QueueIDs: []string{"b", "c"}}
	expired := intentRecord{State: IntentExpired, Variants: []intentVariant{merged}}
	ids := func(l []PQCallView) map[string]string {
		out := map[string]string{}
		for _, c := range l {
			if c.ID == "" {
				t.Fatalf("a payment not made with no ID: %+v", c)
			}
			if _, dup := out[c.ID]; dup {
				t.Fatalf("two payments not made share ID %s", c.ID)
			}
			out[c.ID] = c.To + ":" + c.ValueWei
		}
		return out
	}
	all := ids(unmadeCalls(expired, gasKey, nil))
	if len(all) != 2 {
		t.Fatalf("not made %v, want bob and carol", all)
	}
	// Bob's entry back in the queue: carol keeps her ID, though she's first now
	rest := unmadeCalls(expired, gasKey, map[string]bool{"b": true})
	if len(rest) != 1 || rest[0].To != carol.Hex() || all[rest[0].ID] != carol.Hex()+":2" {
		t.Errorf("carol alone: %+v, want her ID from %v", rest, all)
	}

	// Bob twice in one variant, the winner paying one: one left, the first
	// copy's ID after what was paid; both copies' IDs when nothing was
	twice := intentVariant{Digest: util.Hash{3}, Calls: []intentCall{call(bob, "1"), call(bob, "1")}, QueueIDs: []string{"b1", "b2"}}
	once := intentVariant{Digest: util.Hash{4}, Calls: []intentCall{call(bob, "1")}, QueueIDs: []string{"b1"}}
	both := ids(unmadeCalls(intentRecord{State: IntentExpired, Variants: []intentVariant{twice}}, gasKey, nil))
	if len(both) != 2 {
		t.Fatalf("both copies: %v", both)
	}
	left := unmadeCalls(intentRecord{State: IntentFinal, Winner: once.Digest, Variants: []intentVariant{once, twice}}, gasKey, nil)
	if len(left) != 1 || both[left[0].ID] == "" {
		t.Errorf("one copy left: %+v, want one of %v", left, both)
	}
}

// TestPQCancelBound: a cancel is signed with no more fee than its review
// showed: dearer, nothing is sent and it's to be reviewed again (L-a).
func TestPQCancelBound(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	q, err := w.PQCancelQuote(v.ID, sent.Nonce)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.PQCancel(v.ID, sent.Nonce, "1", testPassword)
	isErr(t, "a cancel dearer than reviewed", err, ErrPQPriceChanged, "pq.err.priceChanged")
	if pool := poolTxs(n); len(pool) != 1 || pool[0].Hash().Hex() != sent.Hash {
		t.Fatal("something went out")
	}
	if in, _ := intentsOf(t, w, v.ID); in[0].Cancelling {
		t.Fatal("shown cancelling")
	}
	c, err := w.PQCancel(v.ID, sent.Nonce, q.MaxFeeWei, testPassword)
	if err != nil || c.Hash == "" {
		t.Fatalf("the cancel as reviewed: %+v, %v", c, err)
	}
	if in, _ := intentsOf(t, w, v.ID); !in[0].Cancelling {
		t.Fatal("not cancelling")
	}
	if _, err := w.PQCancel(v.ID, sent.Nonce, "x", testPassword); !errors.Is(err, ErrBadFee) {
		t.Fatalf("an unreadable bound: %v", err)
	}
}

// TestPQCancelBoundRelayed: a cancel through a relay service is held to
// its review too: dearer, no service is handed it and nothing is kept; as
// reviewed, it goes, signed within it (L-a, R26).
func TestPQCancelBoundRelayed(t *testing.T) {
	w, n, v, rec := relayedPQ(t)
	r := newFakeRelayer(t, n, "r")
	r.set("blackhole")
	useRelayers(w, r)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	q, err := w.PQCancelQuote(v.ID, sent.Nonce)
	if err != nil || !q.Relayed {
		t.Fatalf("the cancel's review: %+v, %v", q, err)
	}
	_, err = w.PQCancel(v.ID, sent.Nonce, "1", testPassword)
	isErr(t, "a relayed cancel dearer than reviewed", err, ErrPQPriceChanged, "pq.err.priceChanged")
	if len(r.taken()) != 1 {
		t.Fatal("the service was handed the cancel")
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].Cancelling {
		t.Fatalf("shown cancelling: %+v", in)
	}
	list, _ := w.intentsOf(rec.Address)
	if len(list) != 1 || len(list[0].Variants) != 1 {
		t.Fatalf("something kept: %+v", list)
	}
	c, err := w.PQCancel(v.ID, sent.Nonce, q.MaxFeeWei, testPassword)
	if err != nil || c.Hash == "" {
		t.Fatalf("the cancel as reviewed: %+v, %v", c, err)
	}
	got := r.taken()
	most, _ := new(big.Int).SetString(q.MaxFeeWei, 10)
	if len(got) != 2 || len(got[1].Intent.Calls) != 0 || got[1].Intent.Reserve().Cmp(most) > 0 {
		t.Fatalf("the service got %+v", got)
	}
	if in, _ := intentsOf(t, w, v.ID); !in[0].Cancelling {
		t.Fatal("not cancelling")
	}
}

// TestReviewedMaxFee: the most fee a review shows is the reserve and its
// slack, and is exactly what's signed with at most (L-b).
func TestReviewedMaxFee(t *testing.T) {
	if got := reviewedMaxFee(big.NewInt(1000)); got.Int64() != 1100 {
		t.Fatalf("reviewedMaxFee(1000) = %s", got)
	}
	if got := reviewedMaxFee(big.NewInt(1001)); got.Int64() != 1102 {
		t.Fatalf("reviewedMaxFee(1001) = %s, not rounded up", got)
	}
	b := func(reserve int64) *built {
		return &built{in: &pq.Intent{MaxRefund: big.NewInt(reserve), RelayerFee: new(big.Int)}}
	}
	if feeAbove(b(1100), big.NewInt(1100)) || !feeAbove(b(1101), big.NewInt(1100)) || feeAbove(b(1<<40), nil) {
		t.Fatal("feeAbove isn't the bound itself")
	}
}

// TestPQQuoteIsTheBound: the quote's most fee is what the payment is held
// to: what it's signed with is within it (L-b).
func TestPQQuoteIsTheBound(t *testing.T) {
	w, _, v, _ := deployedPQ(t)
	q, err := w.PQQuote(v.ID, bob.Hex(), lax(1, 10).String())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), q.MaxFeeWei, testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ := intentsOf(t, w, v.ID)
	signed, _ := new(big.Int).SetString(in[0].MaxFeeWei, 10)
	most, _ := new(big.Int).SetString(q.MaxFeeWei, 10)
	if signed.Cmp(most) > 0 || reviewedMaxFee(signed).Cmp(most) < 0 {
		t.Fatalf("signed with %s, quoted up to %s", signed, most)
	}
}

// TestPQQueueStuckWouldFail: a queued payment that would fail now waits,
// marked, while the others go; the Send screen still prices (L-c). So
// does one that fails only at its real amount, and one that fails only
// beside another in the batch, the first of the two going (R13).
func TestPQQueueStuckWouldFail(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	reverts := deployCode(t, n, []byte{0x60, 0x00, 0x60, 0x00, 0xfd}) // REVERT
	// Refuses more than 100 wei: CALLVALUE PUSH1 100 LT PUSH1 8 JUMPI STOP
	// JUMPDEST PUSH1 0 PUSH1 0 REVERT
	upTo100 := deployCode(t, n, []byte{0x34, 0x60, 0x64, 0x10, 0x60, 0x08, 0x57, 0x00, 0x5b, 0x60, 0x00, 0x60, 0x00, 0xfd})
	// Takes one payment, ever: PUSH1 0 SLOAD PUSH1 12 JUMPI PUSH1 1 PUSH1 0
	// SSTORE STOP JUMPDEST PUSH1 0 PUSH1 0 REVERT
	once := deployCode(t, n, []byte{0x60, 0x00, 0x54, 0x60, 0x0c, 0x57, 0x60, 0x01, 0x60, 0x00, 0x55, 0x00, 0x5b, 0x60, 0x00, 0x60, 0x00, 0xfd})
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("queued: %+v, %v", res, err)
	}
	// Queued before their recipients started refusing payments, say
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Queue = append([]pqQueued{{ID: "bad", To: reverts.Hex(), ValueWei: "1"}}, s.Accounts[0].Queue...)
		s.Accounts[0].Queue = append(s.Accounts[0].Queue,
			pqQueued{ID: "big", To: upTo100.Hex(), ValueWei: "1000"},
			pqQueued{ID: "once1", To: once.Hex(), ValueWei: "1"},
			pqQueued{ID: "once2", To: once.Hex(), ValueWei: "1"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	_, q := intentsOf(t, w, v.ID)
	stuck := map[string]string{}
	for _, e := range q {
		stuck[e.ID] = e.Stuck
	}
	if len(q) != 3 || stuck["bad"] != StuckWouldFail || stuck["big"] != StuckWouldFail || stuck["once2"] != StuckWouldFail {
		t.Fatalf("queue %+v", q)
	}
	if _, err := w.PQQuote(v.ID, dave.Hex(), "1"); err != nil {
		t.Fatalf("priced beside a payment that would fail: %v", err)
	}
	minePool(t, n)
	if balanceOf(t, n, carol.Hex()).Cmp(lax(1, 10)) != 0 || balanceOf(t, n, once.Hex()).Int64() != 1 {
		t.Fatal("carol, or the first payment to the contract taking one, waited on them")
	}
	// Still marked on the next look, and nothing more goes
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if _, q := intentsOf(t, w, v.ID); len(q) != 3 || q[0].Stuck != StuckWouldFail || q[1].Stuck != StuckWouldFail || q[2].Stuck != StuckWouldFail {
		t.Fatalf("queue after: %+v", q)
	}
	// One asked for now that would fail beside the queue is the user's error
	_, err := w.PQSend(v.ID, upTo100.Hex(), "1000", "", testPassword)
	isErr(t, "a payment that fails at its amount", err, ErrPQSimulation, "pq.err.simulation")
}

// countEstimates is a node that counts eth_estimateGas calls, and fails
// those whose input carries fail with an error that isn't the node's
// answer (a connection gone), as a transient one would.
type countEstimates struct {
	gasEstimator
	n    *atomic.Int64
	fail []byte
}

func (c countEstimates) EstimateGas(ctx context.Context, msg pq.CallMsg) (uint64, error) {
	c.n.Add(1)
	if c.fail != nil && bytes.Contains(msg.Data, c.fail) {
		return 0, errors.New("connection reset by peer")
	}
	return c.gasEstimator.EstimateGas(ctx, msg)
}

// TestPQQueueFailingBounded: a full queue of payments to a recipient that
// takes one payment, ever, is sorted out in one engine pass with a bounded
// number of simulations, about four per payment, not one round per
// payment that would fail (R63): the first goes, the others wait, marked.
func TestPQQueueFailingBounded(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	once := deployCode(t, n, []byte{0x60, 0x00, 0x54, 0x60, 0x0c, 0x57, 0x60, 0x01, 0x60, 0x00, 0x55, 0x00, 0x5b, 0x60, 0x00, 0x60, 0x00, 0xfd})
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if err := w.updatePQ(func(s *pqStoreFile) error {
		for i := range maxQueue {
			s.Accounts[0].Queue = append(s.Accounts[0].Queue, pqQueued{ID: fmt.Sprintf("once%d", i), To: once.Hex(), ValueWei: "1"})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	var count atomic.Int64
	pqEstimatorForTests = func(e gasEstimator) gasEstimator { return countEstimates{gasEstimator: e, n: &count} }
	t.Cleanup(func() { pqEstimatorForTests = nil })
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if got := count.Load(); got > 4*maxQueue+16 {
		t.Fatalf("%d simulations for %d queued payments", got, maxQueue)
	}
	_, q := intentsOf(t, w, v.ID)
	if len(q) != maxQueue-1 {
		t.Fatalf("%d left queued, want %d", len(q), maxQueue-1)
	}
	for _, e := range q {
		if e.Stuck != StuckWouldFail || e.ID == "once0" {
			t.Fatalf("queue %+v", q)
		}
	}
	minePool(t, n)
	if balanceOf(t, n, once.Hex()).Int64() != 1 {
		t.Fatal("the first payment didn't go")
	}
}

// TestPQQueueTransientNotWouldFail: the node failing as the queue's real
// amounts are priced (no answer) isn't the payments failing: nothing is
// marked as would fail, the pass says what went wrong, and the next one,
// the node back, sends them (R64).
func TestPQQueueTransientNotWouldFail(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(3, 10).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("queued: %+v, %v", res, err)
	}
	minePool(t, n)
	// Carol's real amount, as an ABI word: only the real-amount build has it
	word := common32(lax(3, 10))
	var count atomic.Int64
	pqEstimatorForTests = func(e gasEstimator) gasEstimator { return countEstimates{gasEstimator: e, n: &count, fail: word} }
	t.Cleanup(func() { pqEstimatorForTests = nil })
	if err := w.PQRefresh(testPassword); err == nil || errors.Is(err, ErrPQSimulation) {
		t.Fatalf("the node's failure: %v", err)
	}
	if _, q := intentsOf(t, w, v.ID); len(q) != 1 || q[0].Stuck != "" {
		t.Fatalf("queue %+v", q)
	}
	pqEstimatorForTests = nil
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if balanceOf(t, n, carol.Hex()).Cmp(lax(3, 10)) != 0 {
		t.Fatal("carol wasn't paid once the node was back")
	}
}

// common32 is v as a 32-byte ABI word.
func common32(v *big.Int) []byte {
	return v.FillBytes(make([]byte, 32))
}

// rpcErr is a JSON-RPC error answer.
type rpcErr struct{ msg string }

func (e rpcErr) Error() string  { return e.msg }
func (e rpcErr) ErrorCode() int { return -32000 }

// TestNodeTrouble: what counts as the node's trouble rather than the
// calls failing (R64).
func TestNodeTrouble(t *testing.T) {
	ctx := context.Background()
	done, cancel := context.WithCancel(ctx)
	cancel()
	for _, tc := range []struct {
		ctx  context.Context
		err  error
		want bool
	}{
		{ctx, rpcErr{"execution reverted"}, false},
		{ctx, rpcErr{"gas required exceeds allowance (30000000)"}, false},
		{ctx, rpcErr{"out of gas"}, false},
		{ctx, rpcErr{"missing trie node 1234 (path )"}, true},
		{ctx, rpcErr{"header not found"}, true},
		{ctx, rpcErr{"execution aborted (timeout = 5s)"}, true},
		{ctx, errors.New("connection reset by peer"), true},
		{ctx, fmt.Errorf("wrapped: %w", context.DeadlineExceeded), true},
		{done, rpcErr{"execution reverted"}, true},
	} {
		if got := nodeTrouble(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%v (context over: %v): %v, want %v", tc.err, tc.ctx.Err() != nil, got, tc.want)
		}
	}
}

// TestPQQueueNoRoute: a queue neither the fee reserve nor a relay service
// can send is marked so, and no payment is queued behind what can't go
// (L-c).
func TestPQQueueNoRoute(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Settings.FeeReserve = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	_, err := w.PQSend(v.ID, carol.Hex(), lax(1, 10).String(), "", testPassword)
	isErr(t, "queued with no route", err, ErrPQFeeReserve, "pq.err.feeReserve")
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Queue = []pqQueued{{ID: "q", To: carol.Hex(), ValueWei: "1"}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if _, q := intentsOf(t, w, v.ID); len(q) != 1 || q[0].Stuck != StuckNoRoute {
		t.Fatalf("queue %+v", q)
	}
}

// TestPQLowPricedRelayHandedOn: a relay service that names the payment's
// own transaction, at a price blocks don't take, has it handed on after 3
// blocks rather than held until its deadline (L-d).
func TestPQLowPricedRelayHandedOn(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	low := newFakeRelayer(t, n, "low")
	low.set("lowPrice")
	good := newFakeRelayer(t, n, "good")
	useRelayers(w, low, good)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if len(low.taken()) != 1 || len(poolTxs(n)) != 1 {
		t.Fatal("not with the first service")
	}
	n.MineEmpty(int(pq.HandoffBlocks) - 1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(good.taken()) != 0 {
		t.Fatal("handed on before its time")
	}
	n.MineEmpty(1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if got := good.taken(); len(got) != 1 || got[0].Intent.Nonce.Sign() != 0 {
		t.Fatal("not handed on")
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid exactly once")
	}
}

// TestPQGappedRelayHandedOn: a relay service that names the payment's own
// transaction, well priced but at a nonce past its next, so it waits in
// the pool behind a gap and never runs, has it handed on after 3 blocks
// (R14). What the policy price was as it was handed over is kept.
func TestPQGappedRelayHandedOn(t *testing.T) {
	w, n, v, rec := relayedPQ(t)
	gapped := newFakeRelayer(t, n, "gapped")
	gapped.set("gapped")
	good := newFakeRelayer(t, n, "good")
	useRelayers(w, gapped, good)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if len(gapped.taken()) != 1 {
		t.Fatal("not with the first service")
	}
	list, _ := w.intentsOf(rec.Address)
	if len(list) != 1 || list[0].Variants[0].SubmittedPrice == "" || list[0].Variants[0].TxHash == "" {
		t.Fatalf("kept %+v", list)
	}
	// Known to the node, waiting: not a transaction it never saw
	if _, pending, err := client.NewClient(n.RPC).TransactionByHash(context.Background(), util.HexToHash(list[0].Variants[0].TxHash)); err != nil || !pending {
		t.Fatalf("the gapped transaction: pending %v, %v", pending, err)
	}
	n.MineEmpty(int(pq.HandoffBlocks) - 1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if len(good.taken()) != 0 {
		t.Fatal("handed on before its time")
	}
	n.MineEmpty(1)
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if got := good.taken(); len(got) != 1 || got[0].Intent.Nonce.Sign() != 0 {
		t.Fatal("not handed on")
	}
	minePool(t, n)
	if balanceOf(t, n, bob.Hex()).Cmp(lax(1, 10)) != 0 {
		t.Fatal("bob wasn't paid exactly once")
	}
}

// TestRelayTxStuck: when a relayed payment's transaction, known and
// waiting 3 blocks on, is handed on: below the policy price as it was
// handed over, not today's (R15); behind its sender's unused nonce (R14);
// or after relayStaleBlocks whatever it is.
func TestRelayTxStuck(t *testing.T) {
	gwei := big.NewInt(1e9)
	tx := func(nonce uint64, price *big.Int) *types.Transaction {
		return types.NewTransaction(nonce, util.Address{1}, new(big.Int), 100_000, price, nil)
	}
	at := func(n uint64) func() (uint64, bool) { return func() (uint64, bool) { return n, true } }
	unknown := func() (uint64, bool) { return 0, false }
	v := intentVariant{SubmittedHead: 10, SubmittedPrice: gwei.String()}
	old := intentVariant{SubmittedHead: 10}
	risen := new(big.Int).Mul(gwei, big.NewInt(2))
	for _, tc := range []struct {
		name   string
		v      intentVariant
		tx     *types.Transaction
		head   uint64
		policy *big.Int
		sender func() (uint64, bool)
		stuck  bool
	}{
		{"as quoted, the price risen since", v, tx(5, gwei), 13, risen, at(5), false},
		{"below the price as handed over", v, tx(5, big.NewInt(1e8)), 13, gwei, at(5), true},
		{"below it, the price fallen since", v, tx(5, big.NewInt(5e8)), 13, big.NewInt(1e8), at(5), true},
		{"kept before the price was: today's", old, tx(5, gwei), 13, risen, at(5), true},
		{"kept before the price was, at today's", old, tx(5, gwei), 13, gwei, at(5), false},
		{"behind a gap", v, tx(6, gwei), 13, gwei, at(5), true},
		{"its sender's nonce unknown", v, tx(6, gwei), 13, gwei, unknown, false},
		{"next in line", v, tx(5, gwei), 21, gwei, at(5), false},
		{"waited relayStaleBlocks", v, tx(5, gwei), 10 + relayStaleBlocks, gwei, at(5), true},
	} {
		if got := relayTxStuck(tc.v, tc.tx, tc.head, tc.policy, tc.sender) != ""; got != tc.stuck {
			t.Errorf("%s: stuck %v, want %v", tc.name, got, tc.stuck)
		}
	}
}

// TestPQCancelNoRelayer: a cancel no relay service takes says the payment
// still waits, not that nothing of it was sent (L-e).
func TestPQCancelNoRelayer(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	r := newFakeRelayer(t, n, "r")
	r.set("blackhole")
	useRelayers(w, r)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	r.set("refuse")
	_, err = w.PQCancel(v.ID, sent.Nonce, "", testPassword)
	isErr(t, "a cancel no service takes", err, ErrPQNoRelayerCancel, "pq.err.noRelayerCancel")
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentPending || in[0].Cancelling {
		t.Fatalf("the payment: %+v", in)
	}
}

// TestPQGasNonceNoRoute: a payment whose gas-key transaction another took
// the place of, with no relay service set up, says it can go out again
// only through one (L-f).
func TestPQGasNonceNoRoute(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	takeGasNonce(t, n, rec)
	_, err = w.PQSpeedUp(v.ID, sent.Nonce, testPassword)
	isErr(t, "taken, no relay service", err, ErrPQGasNonceNoRoute, "pq.err.gasNonceNoRoute")
}

// overEstimate is a node that says a signed intent the gas key submits
// uses more gas than any intent reserves.
type overEstimate struct {
	gasEstimator
	gasKey util.Address
}

func (o overEstimate) EstimateGas(ctx context.Context, msg pq.CallMsg) (uint64, error) {
	if msg.From == o.gasKey {
		return 50_000_000, nil
	}
	return o.gasEstimator.EstimateGas(ctx, msg)
}

// TestPQGasAboveReserved: a signed intent the node says would use more
// gas than it reserves (G) isn't sent, and nothing is kept (L-ah, M25).
func TestPQGasAboveReserved(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	pqEstimatorForTests = func(e gasEstimator) gasEstimator {
		return overEstimate{gasEstimator: e, gasKey: util.HexToAddress(rec.GasKey)}
	}
	t.Cleanup(func() { pqEstimatorForTests = nil })
	_, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	isErr(t, "gas above G", err, ErrPQSimulation, "pq.err.simulation")
	if len(poolTxs(n)) != 0 {
		t.Fatal("sent")
	}
	if in, q := intentsOf(t, w, v.ID); len(in) != 0 || len(q) != 0 {
		t.Fatalf("kept %+v, queued %+v", in, q)
	}
	pqEstimatorForTests = nil
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
}

// atReserve is a node that says a signed intent the gas key submits uses
// its reserved gas (G) and over more.
type atReserve struct {
	gasEstimator
	gasKey util.Address
	over   uint64
}

func (o atReserve) EstimateGas(ctx context.Context, msg pq.CallMsg) (uint64, error) {
	if msg.From == o.gasKey {
		if si, err := pq.UnpackExecute(msg.Data); err == nil {
			if g, err := pq.GasFromIntent(&si.Intent); err == nil {
				return g + o.over, nil
			}
		}
	}
	return o.gasEstimator.EstimateGas(ctx, msg)
}

// TestPQGasAtReserved: the bound of L-ah is G itself: a signed intent the
// node says uses exactly G goes, at G; one gas more and it doesn't (R40).
func TestPQGasAtReserved(t *testing.T) {
	w, n, v, rec := deployedPQ(t)
	t.Cleanup(func() { pqEstimatorForTests = nil })
	at := func(over uint64) {
		pqEstimatorForTests = func(e gasEstimator) gasEstimator {
			return atReserve{gasEstimator: e, gasKey: util.HexToAddress(rec.GasKey), over: over}
		}
	}
	at(1)
	_, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	isErr(t, "gas at G+1", err, ErrPQSimulation, "pq.err.simulation")
	if len(poolTxs(n)) != 0 {
		t.Fatal("sent at G+1")
	}
	at(0)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatalf("gas at G: %v", err)
	}
	pool := poolTxs(n)
	if len(pool) != 1 {
		t.Fatal("not sent at G")
	}
	si, err := pq.UnpackExecute(pool[0].Data())
	if err != nil {
		t.Fatal(err)
	}
	if g, err := pq.GasFromIntent(&si.Intent); err != nil || pool[0].Gas() != g {
		t.Fatalf("sent with %d gas, G %d (%v)", pool[0].Gas(), g, err)
	}
}

// TestPQSpeedUpCutOff (R26): a speed-up cut off as it went to the node
// (the wallet locked) says it may be out (Unsure), not that it failed;
// the payment is followed and made once.
func TestPQSpeedUpCutOff(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	pqBeforeBroadcast = w.Lock
	t.Cleanup(func() { pqBeforeBroadcast = nil })
	res, err := w.PQSpeedUp(v.ID, sent.Nonce, testPassword)
	pqBeforeBroadcast = nil
	if err != nil || !res.Unsure || res.Hash != "" || res.Nonce != sent.Nonce {
		t.Fatalf("cut off: %+v, %v", res, err)
	}
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentPending {
		t.Fatalf("not shown waiting: %+v", in)
	}
	payTwice(t, w, n)
	if got := balanceOf(t, n, bob.Hex()); got.Cmp(lax(1, 10)) != 0 {
		t.Fatalf("paid bob %s", got)
	}
}

// TestPQCancelCutOff (R26): a cancel cut off as it went to the node says
// it may be out, and the payment shows cancelling; it's made at most once.
func TestPQCancelCutOff(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	sent, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword)
	if err != nil {
		t.Fatal(err)
	}
	pqBeforeBroadcast = w.Lock
	t.Cleanup(func() { pqBeforeBroadcast = nil })
	res, err := w.PQCancel(v.ID, sent.Nonce, "", testPassword)
	pqBeforeBroadcast = nil
	if err != nil || !res.Unsure || res.Hash != "" || res.Nonce != sent.Nonce {
		t.Fatalf("cut off: %+v, %v", res, err)
	}
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || !in[0].Cancelling {
		t.Fatalf("not shown cancelling: %+v", in)
	}
	payTwice(t, w, n)
	n.MineEmpty(int(w.finalDepth()))
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if got := balanceOf(t, n, bob.Hex()); got.Sign() != 0 && got.Cmp(lax(1, 10)) != 0 {
		t.Fatalf("paid bob %s", got)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 || in[0].State != IntentFinal {
		t.Fatalf("not final: %+v", in)
	}
}

// queueAfterPending queues entries behind a payment that waits, as made
// by mk from the account's balance once that payment is in a block, and
// returns that balance.
func queueAfterPending(t *testing.T, w *Wallet, n *berlintest.Node, v PQAccountView, mk func(bal *big.Int) []pqQueued) *big.Int {
	t.Helper()
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	bal := balanceOf(t, n, v.Address)
	if err := w.updatePQ(func(s *pqStoreFile) error {
		s.Accounts[0].Queue = append(s.Accounts[0].Queue, mk(bal)...)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return bal
}

// TestPQQueueFailingShortThenPicked (R72): payments the budget leaves out
// beside the first ones, which fail at their amounts, are found in the
// same round as those picked, each tried on its own: a good one queued
// after them all goes in the same pass, rather than being marked as would
// fail once the rounds run out.
func TestPQQueueFailingShortThenPicked(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	// Refuses more than 100 wei
	upTo100 := deployCode(t, n, []byte{0x34, 0x60, 0x64, 0x10, 0x60, 0x08, 0x57, 0x00, 0x5b, 0x60, 0x00, 0x60, 0x00, 0xfd})
	var each *big.Int
	queueAfterPending(t, w, n, v, func(bal *big.Int) []pqQueued {
		each = new(big.Int).Div(new(big.Int).Mul(bal, big.NewInt(2)), big.NewInt(7)) // three fit, a fourth doesn't
		var q []pqQueued
		for i := range 12 {
			q = append(q, pqQueued{ID: fmt.Sprintf("bad%d", i), To: upTo100.Hex(), ValueWei: each.String()})
		}
		return append(q, pqQueued{ID: "good", To: dave.Hex(), ValueWei: each.String()})
	})
	var count atomic.Int64
	pqEstimatorForTests = func(e gasEstimator) gasEstimator { return countEstimates{gasEstimator: e, n: &count} }
	t.Cleanup(func() { pqEstimatorForTests = nil })
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if got := count.Load(); got > 4*maxQueue+16 {
		t.Fatalf("%d simulations for 13 queued payments", got)
	}
	_, q := intentsOf(t, w, v.ID)
	if len(q) != 12 {
		t.Fatalf("%d left queued, want 12: %+v", len(q), q)
	}
	for _, e := range q {
		if e.ID == "good" || e.Stuck != StuckWouldFail {
			t.Fatalf("queue %+v", q)
		}
	}
	minePool(t, n)
	if balanceOf(t, n, dave.Hex()).Cmp(each) != 0 {
		t.Fatal("the good payment didn't go")
	}
}

// TestPQQueueLastRound (R72): payments that fail only together, at their
// amounts, and are picked a few at a time, take every round sendQueue
// has. Its last one still simulates what it picked: the one of them that
// runs goes, those that fail beside it wait, marked, and those the budget
// left out wait for funds, not marked as would fail; the next pass sends
// the good one queued last. Each pass is bounded.
func TestPQQueueLastRound(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	var each *big.Int
	var capped util.Address
	queueAfterPending(t, w, n, v, func(bal *big.Int) []pqQueued {
		each = new(big.Int).Div(new(big.Int).Mul(bal, big.NewInt(2)), big.NewInt(7))
		// Refuses a payment that leaves it holding more than one and a half
		// of them: SELFBALANCE PUSH32 limit GT PUSH1 43 JUMPI PUSH1 0 PUSH1 0
		// REVERT JUMPDEST STOP
		limit := new(big.Int).Div(new(big.Int).Mul(each, big.NewInt(3)), big.NewInt(2))
		code := append([]byte{0x47, 0x7f}, limit.FillBytes(make([]byte, 32))...)
		code = append(code, 0x11, 0x60, 0x2b, 0x57, 0x60, 0x00, 0x60, 0x00, 0xfd, 0x5b, 0x00)
		capped = deployCode(t, n, code)
		var q []pqQueued
		for i := range 13 {
			q = append(q, pqQueued{ID: fmt.Sprintf("c%d", i), To: capped.Hex(), ValueWei: each.String()})
		}
		return append(q, pqQueued{ID: "good", To: dave.Hex(), ValueWei: each.String()})
	})
	var count atomic.Int64
	pqEstimatorForTests = func(e gasEstimator) gasEstimator { return countEstimates{gasEstimator: e, n: &count} }
	t.Cleanup(func() { pqEstimatorForTests = nil })
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if got := count.Load(); got > 6*maxQueue {
		t.Fatalf("%d simulations for 14 queued payments", got)
	}
	if len(poolTxs(n)) != 1 {
		t.Fatal("nothing went in the last round")
	}
	_, q := intentsOf(t, w, v.ID)
	stuck := map[string]string{}
	for _, e := range q {
		stuck[e.ID] = e.Stuck
	}
	if _, ok := stuck["c0"]; ok || len(q) != 13 {
		t.Fatalf("queue %+v", q)
	}
	for i := 1; i <= 10; i++ {
		if s := stuck[fmt.Sprintf("c%d", i)]; s != StuckWouldFail {
			t.Fatalf("c%d: %q, queue %+v", i, s, q)
		}
	}
	for _, id := range []string{"c11", "c12", "good"} {
		if stuck[id] != StuckNoFunds {
			t.Fatalf("%s: %q, queue %+v", id, stuck[id], q)
		}
	}
	minePool(t, n)
	if balanceOf(t, n, capped.Hex()).Cmp(each) != 0 {
		t.Fatal("the one that runs didn't go")
	}
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	if balanceOf(t, n, dave.Hex()).Cmp(each) != 0 || balanceOf(t, n, capped.Hex()).Cmp(each) != 0 {
		t.Fatalf("paid dave %s, the contract %s", balanceOf(t, n, dave.Hex()), balanceOf(t, n, capped.Hex()))
	}
}
