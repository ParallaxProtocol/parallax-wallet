// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/util"
)

// returnsWithin runs f and fails the test if it hasn't returned after d: a lock
// taken in the wrong order hangs instead of failing.
func returnsWithin(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("%s didn't return within %s: a deadlock", what, d)
	}
}

// TestUnlockTakesNoStoreLockUnderKeyMu: unlocking reads the quantum-safe
// store only once it has let keyMu go, so whatever holds the store's lock
// while it waits for keyMu (an engine pass deriving keys) isn't held up by
// an unlock waiting for the store (H4: pq.mu → keyMu, never the reverse).
func TestUnlockTakesNoStoreLockUnderKeyMu(t *testing.T) {
	w, _ := newTestWallet(t)
	if err := w.addPQAccount(testPQAccount("seed-1", 0)); err != nil {
		t.Fatal(err)
	}
	w.Lock()

	// An engine pass holding the store's lock
	w.pq.mu.Lock()
	unlocked := make(chan error, 1)
	go func() { unlocked <- w.Unlock(testPassword) }()
	// It reaches keyMu, as it derives keys, though the unlock waits on the store
	returnsWithin(t, 5*time.Second, "keyMu while an unlock waits for the store", func() {
		w.keyMu.Lock()
		w.keyMu.Unlock()
	})
	w.pq.mu.Unlock()
	select {
	case err := <-unlocked:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the unlock didn't finish once the store was let go")
	}
	// The owners were noted as it unlocked
	if !w.ownsPQ("seed-1") {
		t.Fatal("the phrase owning a quantum-safe account wasn't noted as the wallet unlocked")
	}
}

// TestSessionContextEndsWithLock: what runs on the session's behalf ends
// as the wallet locks, with ErrLocked as the cause, and a new unlock
// starts a new one.
func TestSessionContextEndsWithLock(t *testing.T) {
	w, _ := newTestWallet(t)
	ctx, err := w.sessionContext()
	if err != nil {
		t.Fatal(err)
	}
	op, cancel, err := w.pqContext(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	w.Lock()
	if ctx.Err() == nil || !errors.Is(stillOn(op), ErrLocked) {
		t.Fatalf("the session's context outlived the lock: %v, %v", ctx.Err(), stillOn(op))
	}
	if _, err := w.sessionContext(); !errors.Is(err, ErrLocked) {
		t.Fatalf("a context while locked: %v", err)
	}
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	again, err := w.sessionContext()
	if err != nil || again.Err() != nil {
		t.Fatalf("after unlocking again: %v", err)
	}
}

// TestEngineVersusUnlock: engine passes, payments and lock/unlock cycles
// running together never deadlock (H4), and the race detector finds
// nothing in the store's copies and commits (M8).
func TestEngineVersusUnlock(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 100).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 100).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("queued: %+v, %v", res, err)
	}
	minePool(t, n)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	run := func(f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
					f()
				}
			}
		}()
	}
	run(func() { _ = w.withPasswordQuiet(func(p string) error { return w.PQRefresh(p) }) })
	run(func() {
		w.Lock()
		time.Sleep(5 * time.Millisecond)
		_ = w.Unlock(testPassword)
		time.Sleep(20 * time.Millisecond)
	})
	run(func() {
		_ = w.Info()
		_, _, _ = w.PQIntents(v.ID)
		_ = w.isOwnPQ(bob)
	})
	time.Sleep(4 * time.Second)
	close(stop)
	returnsWithin(t, 2*time.Minute, "the engine, the readers and lock/unlock", wg.Wait)
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	// Whatever the locks cut short, carol is paid once, at most
	if err := w.PQRefresh(testPassword); err != nil {
		t.Log(err)
	}
	minePool(t, n)
	if got := balanceOf(t, n, carol.Hex()); got.Cmp(lax(1, 100)) > 0 {
		t.Fatalf("carol was paid %s", got)
	}
}

// slowRelayer is a fake relay service whose status answer waits until
// released, or the asker gives up: a slow service, or one over Tor.
func slowRelayer(t *testing.T, f *fakeRelayer) (url string, asked <-chan struct{}, release func()) {
	t.Helper()
	ask := make(chan struct{}, 16)
	free := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc(pq.PathQuote, f.quote)
	mux.HandleFunc(pq.PathSubmit, f.submit)
	mux.HandleFunc(pq.PathStatus, func(rw http.ResponseWriter, r *http.Request) {
		ask <- struct{}{}
		select {
		case <-free:
		case <-r.Context().Done():
		}
		f.status(rw, r)
	})
	srv := httptest.NewServer(mux)
	var once sync.Once
	rel := func() { once.Do(func() { close(free) }) }
	t.Cleanup(func() { rel(); srv.Close() })
	return srv.URL, ask, rel
}

// TestEngineHoldsNoStoreLockOverIO: while an engine pass waits on a slow
// relay service, the account list, the payments and the history read at
// once (M8); and the wallet locking ends the pass there (H4), well before
// the service's timeout, signing nothing more.
func TestEngineHoldsNoStoreLockOverIO(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	f := newFakeRelayer(t, n, "slow")
	f.set("blackhole") // takes it, sends nothing, says pending
	url, asked, release := slowRelayer(t, f)
	w.node.cfg.cfg.PQRelayers = []string{url}
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 10).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	taken := len(f.taken())

	result := make(chan error, 1)
	start := time.Now()
	go func() { result <- w.PQRefresh(testPassword) }()
	select {
	case <-asked:
	case <-time.After(time.Minute):
		t.Fatal("the engine never asked the relay service how the payment is doing")
	}
	// Mid-pass: the readers don't wait for it
	returnsWithin(t, 2*time.Second, "the readers during an engine pass", func() {
		if _, err := w.pqAccounts(); err != nil {
			t.Error(err)
		}
		if _, _, err := w.PQIntents(v.ID); err != nil {
			t.Error(err)
		}
		_ = w.Info()
		if err := w.renamePQ(v.ID, "Renamed"); err != nil {
			t.Error(err)
		}
	})
	// Locked: the pass ends at once
	w.Lock()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("a pass cut short by the lock reported nothing")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the engine went on after the wallet locked")
	}
	if took := time.Since(start); took >= relayStatusTimeout {
		t.Fatalf("the pass ended only after %s", took)
	}
	release()
	if len(f.taken()) != taken {
		t.Fatal("something was signed and offered after the lock")
	}
	if err := w.Unlock(testPassword); err != nil {
		t.Fatal(err)
	}
	// The rename made mid-pass survived the pass's write-back
	if recs, _ := w.pqAccounts(); recs[0].Name != "Renamed" {
		t.Fatalf("a rename during the pass was lost: %q", recs[0].Name)
	}
}

// TestQueueHandOffSurvivesALostSave: the engine sends the queue, and the
// save that takes it out of pq.sealed never lands (the wallet locked, a
// crash, a full disk). The kept intent carries the queued payment's ID,
// so it isn't paid again once that intent is in a block, isn't shown as
// queued, and can't be taken out as if unsent (H3).
func TestQueueHandOffSurvivesALostSave(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 100).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(2, 100).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("queued: %+v, %v", res, err)
	}
	_, queue := intentsOf(t, w, v.ID)
	if len(queue) != 1 {
		t.Fatalf("queue %+v", queue)
	}
	queued := queue[0].ID
	stale, err := os.ReadFile(w.pqPath())
	if err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	// The engine sends the queue at the next nonce...
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	in, _ := intentsOf(t, w, v.ID)
	if len(in) != 2 || in[0].Nonce != 1 || in[0].State != IntentPending {
		t.Fatalf("the queue didn't go out: %+v", in)
	}
	// ...and pq.sealed is as before it, the queued payment still in it
	if err := os.WriteFile(w.pqPath(), stale, 0o600); err != nil {
		t.Fatal(err)
	}
	recs, _ := w.pqAccounts()
	if len(recs[0].Queue) != 1 {
		t.Fatal("the lost save isn't simulated")
	}
	if _, queue := intentsOf(t, w, v.ID); len(queue) != 0 {
		t.Fatalf("a payment a kept intent carries shows as queued: %+v", queue)
	}
	if err := w.PQUnqueue(v.ID, queued); !errors.Is(err, ErrPQUnknownQueue) {
		t.Fatalf("a payment already sent was taken out of the queue: %v", err)
	}
	minePool(t, n)
	for range 3 {
		if err := w.PQRefresh(testPassword); err != nil {
			t.Fatal(err)
		}
		minePool(t, n)
	}
	if got := balanceOf(t, n, carol.Hex()); got.Cmp(lax(2, 100)) != 0 {
		t.Fatalf("carol was paid %s, not once", got)
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 2 {
		t.Fatalf("intents %+v", in)
	}
	// The stale entry is gone from the store too
	if recs, _ := w.pqAccounts(); len(recs[0].Queue) != 0 {
		t.Fatalf("queue left: %+v", recs[0].Queue)
	}
}

// TestUnqueueRacesTheEngine: a queued payment taken out while the engine
// signs the queue isn't sent: the intent is kept only if every payment it
// carries still waits in the store's queue (keepVariant's check).
func TestUnqueueRacesTheEngine(t *testing.T) {
	w, n, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 100).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := w.PQSend(v.ID, carol.Hex(), lax(2, 100).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	minePool(t, n)
	// The engine's copy, taken before the user takes carol's payment out
	recs, _ := w.pqAccounts()
	a := cloneAccount(recs[0])
	_, queue := intentsOf(t, w, v.ID)
	if err := w.PQUnqueue(v.ID, queue[0].ID); err != nil {
		t.Fatal(err)
	}
	ctx, cancel, err := w.pqContext(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	sc, done, err := w.newPQSendContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	entry, err := w.pqEntry(&a)
	if err != nil {
		t.Fatal(err)
	}
	w.pq.opMu.Lock()
	_, err = w.sendQueue(sc, &a, &entry, nil, testPassword, "")
	w.pq.opMu.Unlock()
	if !errors.Is(err, ErrPQUnknownQueue) {
		t.Fatalf("the queue went out with a payment taken out of it: %v", err)
	}
	if len(poolTxs(n)) != 0 {
		t.Fatal("something was broadcast")
	}
	if in, _ := intentsOf(t, w, v.ID); len(in) != 1 {
		t.Fatalf("an intent was kept: %+v", in)
	}
}

// TestQueueCap: an account's queue holds at most maxQueue payments, all
// of which go out in one intent (L13).
func TestQueueCap(t *testing.T) {
	w, _, v, _ := deployedPQ(t)
	if _, err := w.PQSend(v.ID, bob.Hex(), "1", "", testPassword); err != nil {
		t.Fatal(err)
	}
	for i := range maxQueue {
		if res, err := w.PQSend(v.ID, carol.Hex(), "1", "", testPassword); err != nil || !res.Queued {
			t.Fatalf("payment %d: %+v, %v", i, res, err)
		}
	}
	if _, err := w.PQSend(v.ID, carol.Hex(), "1", "", testPassword); !errors.Is(err, ErrPQQueueFull) {
		t.Fatalf("past the cap: %v", err)
	}
	if _, queue := intentsOf(t, w, v.ID); len(queue) != maxQueue {
		t.Fatalf("queue of %d", len(queue))
	}
}

// countingRelayer counts the quotes and submits a fake relay service is
// asked for.
func countingRelayer(t *testing.T, f *fakeRelayer) (url string, quotes, submits *atomic.Int32) {
	t.Helper()
	quotes, submits = new(atomic.Int32), new(atomic.Int32)
	mux := http.NewServeMux()
	mux.HandleFunc(pq.PathQuote, func(rw http.ResponseWriter, r *http.Request) { quotes.Add(1); f.quote(rw, r) })
	mux.HandleFunc(pq.PathSubmit, func(rw http.ResponseWriter, r *http.Request) { submits.Add(1); f.submit(rw, r) })
	mux.HandleFunc(pq.PathStatus, f.status)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL, quotes, submits
}

// TestEngineBacksOffRefusingRelays: a relay service that refuses the
// queue's intent isn't asked again, nor anything signed for it, on every
// pass: the engine waits out its failures (L56). What the user asks for
// tries it all the same.
func TestEngineBacksOffRefusingRelays(t *testing.T) {
	w, n, v, _ := relayedPQ(t)
	f := newFakeRelayer(t, n, "r")
	url, quotes, submits := countingRelayer(t, f)
	w.node.cfg.cfg.PQRelayers = []string{url}
	if _, err := w.PQSend(v.ID, bob.Hex(), lax(1, 100).String(), "", testPassword); err != nil {
		t.Fatal(err)
	}
	if res, err := w.PQSend(v.ID, carol.Hex(), lax(1, 100).String(), "", testPassword); err != nil || !res.Queued {
		t.Fatalf("queued: %+v, %v", res, err)
	}
	minePool(t, n)
	f.set("refuse")
	// The queue goes to the service, which refuses it, signed and open
	sBefore := submits.Load()
	if err := w.PQRefresh(testPassword); !errors.Is(err, ErrPQNoRelayer) {
		t.Fatalf("first pass: %v", err)
	}
	q0, s0 := quotes.Load(), submits.Load()
	if s0-sBefore != 2 {
		t.Fatalf("submits on the first pass: %d", s0-sBefore)
	}
	for range 3 {
		if err := w.PQRefresh(testPassword); !errors.Is(err, ErrPQNoRelayer) {
			t.Fatalf("a later pass: %v", err)
		}
	}
	if quotes.Load() != q0 || submits.Load() != s0 {
		t.Fatalf("asked again at once: quotes %d → %d, submits %d → %d", q0, quotes.Load(), s0, submits.Load())
	}
	// Its wait over, it's asked again, and takes it now
	w.pq.relays.mu.Lock()
	for k, r := range w.pq.relays.m {
		r.next = time.Now().Add(-time.Second)
		w.pq.relays.m[k] = r
	}
	w.pq.relays.mu.Unlock()
	f.set("")
	if err := w.PQRefresh(testPassword); err != nil {
		t.Fatal(err)
	}
	if submits.Load() != s0+1 {
		t.Fatalf("not asked again once due: %d", submits.Load())
	}
	minePool(t, n)
	if balanceOf(t, n, carol.Hex()).Cmp(lax(1, 100)) != 0 {
		t.Fatal("carol wasn't paid")
	}
}

// TestRelayBackoffGrows: each failure in a row doubles the wait, up to
// relayRetryMax; a success forgets them.
func TestRelayBackoffGrows(t *testing.T) {
	w := &Wallet{}
	k := relayKey{account: "0xa", nonce: 1, relayer: "https://r"}
	engine := &pqSendContext{engine: true}
	if !w.relayDue(engine, k) {
		t.Fatal("not due before any failure")
	}
	var waits []time.Duration
	for range 8 {
		w.relayFailed(k)
		waits = append(waits, time.Until(w.pq.relays.m[k].next).Round(time.Second))
	}
	if waits[0] != relayRetryFirst || waits[1] != 2*relayRetryFirst || waits[7] != relayRetryMax {
		t.Fatalf("waits %v", waits)
	}
	if w.relayDue(engine, k) {
		t.Fatal("due while waiting")
	}
	if !w.relayDue(&pqSendContext{}, k) {
		t.Fatal("what the user asks for waited")
	}
	w.relayTook(k)
	if !w.relayDue(engine, k) {
		t.Fatal("still waiting after a success")
	}
}

// TestEnginePassRecoversAndErases: a pass that panics is recovered,
// reported once and reported back for the loop to pause (L20); the
// unlocked pass runs under the app's erasing, the locked one, which uses
// no password, doesn't (M7).
func TestEnginePassRecoversAndErases(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	w, _ := pqWallet(t)
	var erased atomic.Int32
	w.SetSecretRunner(func(f func()) { erased.Add(1); f() })
	if w.enginePass(context.Background()) {
		t.Fatal("an unlocked pass with nothing to do panicked")
	}
	if erased.Load() != 1 {
		t.Fatalf("the unlocked pass ran under the erasing %d times", erased.Load())
	}

	// Locked, the background signer tells the app, whose handler panics
	w.SetBackgroundEmitter(func(BackgroundEvent) { panic("a bug") })
	w.bg.mu.Lock()
	w.bg.waiting = []string{"pq:x"}
	w.bg.mu.Unlock()
	w.Lock()
	var alerts atomic.Int32
	old := crashAlert
	crashAlert = func(string) { alerts.Add(1) }
	defer func() { crashAlert = old }()
	if !w.enginePass(context.Background()) {
		t.Fatal("the panic wasn't reported back")
	}
	w.ResetTold()
	if !w.enginePass(context.Background()) {
		t.Fatal("the second panic wasn't reported back")
	}
	if alerts.Load() != 1 {
		t.Fatalf("crash alerts: %d", alerts.Load())
	}
	if erased.Load() != 1 {
		t.Fatal("the locked pass ran under the erasing")
	}
	dir, _ := os.UserConfigDir()
	reports, _ := filepath.Glob(filepath.Join(dir, "*", "crash-*.log"))
	if len(reports) != 1 {
		t.Fatalf("crash reports: %v", reports)
	}
}

// TestCopyToHoldsOffTheStore: moving the wallet holds the quantum-safe
// store's lock while it copies and locks the wallet before letting it
// go, so nothing written after the copy is left behind on the original
// (L22).
func TestCopyToHoldsOffTheStore(t *testing.T) {
	w, _ := newTestWallet(t)
	if err := w.addPQAccount(testPQAccount("seed-1", 0)); err != nil {
		t.Fatal(err)
	}
	w.pq.mu.Lock()
	copied := make(chan error, 1)
	go func() {
		_, err := w.CopyTo(filepath.Join(t.TempDir(), "wallet"))
		copied <- err
	}()
	select {
	case <-copied:
		t.Fatal("the copy didn't wait for the store's lock")
	case <-time.After(200 * time.Millisecond):
	}
	w.pq.mu.Unlock()
	if err := <-copied; err != nil {
		t.Fatal(err)
	}
	if w.Unlocked() {
		t.Fatal("the wallet is unlocked after its copy")
	}
	if err := w.recordIntent("0xa", 0, intentVariant{Digest: util.Hash{1}}); !errors.Is(err, ErrLocked) {
		t.Fatalf("written after the copy: %v", err)
	}
}

// TestMergeAccount: a write-back keeps what changed meanwhile and takes
// what the operation changed, queue entries included.
func TestMergeAccount(t *testing.T) {
	before := testPQAccount("seed-1", 0)
	before.Queue = []pqQueued{{ID: "a"}, {ID: "b"}}
	after := cloneAccount(before)
	after.State, after.Drained = PQDeployed, true
	after.Queue = []pqQueued{{ID: "b"}, {ID: "fresh"}}
	cur := cloneAccount(before)
	cur.Name = "Renamed"
	cur.Settings.FeeReserve = !before.Settings.FeeReserve
	cur.Queue = []pqQueued{{ID: "a"}, {ID: "c"}} // b taken out, c added meanwhile
	mergeAccount(&cur, before, after)
	if cur.State != PQDeployed || !cur.Drained || cur.Name != "Renamed" || cur.Settings.FeeReserve == before.Settings.FeeReserve {
		t.Fatalf("merged %+v", cur)
	}
	var ids []string
	for _, q := range cur.Queue {
		ids = append(ids, q.ID)
	}
	if len(ids) != 2 || ids[0] != "c" || ids[1] != "fresh" {
		t.Fatalf("queue %v", ids)
	}
}

// TestKeyMuAlwaysLetGo (R25): every section of the backend that takes
// keyMu lets it go by a defer (or through underKeyMu), so a panic the
// bridge or an engine pass recovers from never leaves it held, which
// would hang every signature, unlock and pass after it.
func TestKeyMuAlwaysLetGo(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(src), "\n")
		for i, l := range lines {
			if strings.TrimSpace(l) != "w.keyMu.Lock()" {
				continue
			}
			if i+1 >= len(lines) || strings.TrimSpace(lines[i+1]) != "defer w.keyMu.Unlock()" {
				t.Errorf("%s:%d: keyMu taken without a deferred unlock", f, i+1)
			}
		}
	}
}
