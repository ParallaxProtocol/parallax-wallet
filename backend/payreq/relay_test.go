// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/gorilla/websocket"
)

// fakeRelay is just enough of a NIP-01 relay: it stores the events it is
// sent, answers a REQ with the stored ones matching, then EOSE, and pushes
// new ones to the subscriptions they match.
type fakeRelay struct {
	t   *testing.T
	srv *httptest.Server

	mu     sync.Mutex
	events []Event
	conns  map[*fakeConn]struct{}
	total  int    // connections ever accepted
	reject string // when set, every EVENT is refused with it
	silent bool   // when set, no EVENT is answered
	// sendAll sends every stored event, matching or not, as a relay that
	// ignores filters would
	sendAll bool
}

type fakeConn struct {
	ws   *websocket.Conn
	wmu  sync.Mutex
	subs map[string][]Filter // guarded by fakeRelay.mu
}

func (c *fakeConn) send(v any) {
	b, _ := json.Marshal(v)
	c.sendRaw(b)
}

func (c *fakeConn) sendRaw(b []byte) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	c.ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	c.ws.WriteMessage(websocket.TextMessage, b)
}

func newFakeRelay(t *testing.T) *fakeRelay {
	f := &fakeRelay{t: t, conns: make(map[*fakeConn]struct{})}
	up := websocket.Upgrader{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		c := &fakeConn{ws: ws, subs: make(map[string][]Filter)}
		f.mu.Lock()
		f.conns[c] = struct{}{}
		f.total++
		f.mu.Unlock()
		defer func() {
			f.mu.Lock()
			delete(f.conns, c)
			f.mu.Unlock()
			ws.Close()
		}()
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			f.handle(c, data)
		}
	}))
	t.Cleanup(func() {
		f.drop()
		f.srv.Close()
	})
	return f
}

func (f *fakeRelay) url() string { return "ws://" + strings.TrimPrefix(f.srv.URL, "http://") }

func (f *fakeRelay) handle(c *fakeConn, data []byte) {
	var msg []json.RawMessage
	if json.Unmarshal(data, &msg) != nil || len(msg) < 2 {
		return
	}
	var label string
	json.Unmarshal(msg[0], &label)
	switch label {
	case "EVENT":
		var ev Event
		json.Unmarshal(msg[1], &ev)
		f.mu.Lock()
		reject, silent := f.reject, f.silent
		f.mu.Unlock()
		if silent {
			return
		}
		if reject != "" {
			c.send([]any{"OK", ev.ID, false, reject})
			return
		}
		if ev.Verify() != nil {
			c.send([]any{"OK", ev.ID, false, "invalid: bad signature"})
			return
		}
		c.send([]any{"OK", ev.ID, true, ""})
		f.push(ev)
	case "REQ":
		var id string
		json.Unmarshal(msg[1], &id)
		var filters []Filter
		for _, raw := range msg[2:] {
			var fl Filter
			json.Unmarshal(raw, &fl)
			filters = append(filters, fl)
		}
		f.mu.Lock()
		c.subs[id] = filters
		var out []Event
		for _, ev := range f.events {
			if f.sendAll || matchesAny(filters, &ev) {
				out = append(out, ev)
			}
		}
		f.mu.Unlock()
		for _, ev := range out {
			c.send([]any{"EVENT", id, ev})
		}
		c.send([]any{"EOSE", id})
	case "CLOSE":
		var id string
		json.Unmarshal(msg[1], &id)
		f.mu.Lock()
		delete(c.subs, id)
		f.mu.Unlock()
	}
}

// push stores ev, unchecked, and sends it to the subscriptions it matches.
func (f *fakeRelay) push(ev Event) {
	type to struct {
		c  *fakeConn
		id string
	}
	var sends []to
	f.mu.Lock()
	f.events = append(f.events, ev)
	for c := range f.conns {
		for id, filters := range c.subs {
			if f.sendAll || matchesAny(filters, &ev) {
				sends = append(sends, to{c, id})
			}
		}
	}
	f.mu.Unlock()
	for _, s := range sends {
		s.c.send([]any{"EVENT", s.id, ev})
	}
}

// broadcast sends raw to every connection.
func (f *fakeRelay) broadcast(raw []byte) {
	f.mu.Lock()
	var cs []*fakeConn
	for c := range f.conns {
		cs = append(cs, c)
	}
	f.mu.Unlock()
	for _, c := range cs {
		c.sendRaw(raw)
	}
}

// drop closes every connection from the relay's side.
func (f *fakeRelay) drop() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := range f.conns {
		c.ws.Close()
	}
}

func (f *fakeRelay) stats() (total int, subs []map[string][]Filter) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for c := range f.conns {
		m := make(map[string][]Filter)
		for k, v := range c.subs {
			m[k] = v
		}
		subs = append(subs, m)
	}
	return f.total, subs
}

func (f *fakeRelay) setReject(s string) {
	f.mu.Lock()
	f.reject = s
	f.mu.Unlock()
}

func testKey(t *testing.T) *btcec.PrivateKey {
	t.Helper()
	k, err := GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func signed(t *testing.T, key *btcec.PrivateKey, kind int, createdAt int64, tags ...[]string) Event {
	t.Helper()
	ev := Event{PubKey: PublicKeyHex(key), CreatedAt: createdAt, Kind: kind, Tags: tags, Content: "x"}
	if err := ev.Sign(key); err != nil {
		t.Fatal(err)
	}
	return ev
}

func testConnect(t *testing.T, f *fakeRelay) *Relay {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := connect(ctx, f.url(), DirectDialer, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func testPool(t *testing.T, relays ...*fakeRelay) *Pool {
	t.Helper()
	cfg := PoolConfig{insecure: true, backoffMin: 20 * time.Millisecond}
	for _, f := range relays {
		cfg.Relays = append(cfg.Relays, f.url())
	}
	p, err := NewPool(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	return p
}

func ctx5(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func next(t *testing.T, ch <-chan Event) Event {
	t.Helper()
	select {
	case ev := <-ch:
		return ev
	case <-time.After(5 * time.Second):
		t.Fatal("no event")
	}
	return Event{}
}

func none(t *testing.T, ch <-chan Event, d time.Duration) {
	t.Helper()
	select {
	case ev := <-ch:
		t.Fatalf("unexpected event %s", ev.ID)
	case <-time.After(d):
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestRelayURLs: only what ValidRelay takes is dialled, ws:// to this
// computer only by the tests' own option; a direct dial refuses an onion.
func TestRelayURLs(t *testing.T) {
	f := newFakeRelay(t)
	if _, err := Connect(context.Background(), f.url(), DirectDialer); !errors.Is(err, ErrRelayURL) {
		t.Fatalf("ws:// relay: %v", err)
	}
	if _, err := NewPool(PoolConfig{Relays: []string{f.url()}}); !errors.Is(err, ErrRelayURL) {
		t.Fatalf("ws:// relay in a pool: %v", err)
	}
	if _, err := NewPool(PoolConfig{}); !errors.Is(err, ErrNoRelays) {
		t.Fatalf("no relays: %v", err)
	}
	if _, err := DirectDialer(context.Background(), "ws://abcdefghijklmnop.onion"); !errors.Is(err, ErrOnionDirect) {
		t.Fatalf("onion, directly: %v", err)
	}
}

func TestRelayPublish(t *testing.T) {
	f := newFakeRelay(t)
	r := testConnect(t, f)
	key := testKey(t)
	ev := signed(t, key, KindGiftWrap, 1000, []string{"p", PublicKeyHex(key)})
	if err := r.Publish(ctx5(t), ev); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.Query(ctx5(t), Filter{IDs: []string{ev.ID}}); len(got) != 1 {
		t.Fatalf("stored %d", len(got))
	}

	f.setReject("blocked: not today")
	err := r.Publish(ctx5(t), signed(t, key, KindGiftWrap, 1001))
	if !errors.Is(err, ErrRejected) || !strings.Contains(err.Error(), "not today") {
		t.Fatalf("rejected: %v", err)
	}

	// No answer: a deadline, not a wait forever
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	f.mu.Lock()
	f.reject, f.silent = "", true
	f.mu.Unlock()
	if err := r.Publish(ctx, ev); err == nil {
		t.Fatal("published without the relay's OK")
	}
	r.mu.Lock()
	waiting := len(r.oks)
	r.mu.Unlock()
	if waiting != 0 {
		t.Fatal("a publish given up on still waits for its OK")
	}
}

func TestRelayQuery(t *testing.T) {
	f := newFakeRelay(t)
	a, b := testKey(t), testKey(t)
	pa, pb := PublicKeyHex(a), PublicKeyHex(b)
	f.push(signed(t, a, KindGiftWrap, 100, []string{"p", pa}))
	f.push(signed(t, a, KindGiftWrap, 200, []string{"p", pa}))
	f.push(signed(t, b, KindGiftWrap, 300, []string{"p", pb}))
	f.push(signed(t, a, KindAnnouncement, 400, []string{"d", "2110:0xabc"}))
	r := testConnect(t, f)

	for _, c := range []struct {
		f    Filter
		want int
	}{
		{Filter{Kinds: []int{KindGiftWrap}, P: []string{pa}}, 2},
		{Filter{Kinds: []int{KindGiftWrap}, P: []string{pa}, Since: 150}, 1},
		{Filter{Kinds: []int{KindGiftWrap}}, 3},
		{Filter{Kinds: []int{KindAnnouncement}, D: []string{"2110:0xabc"}}, 1},
		{Filter{Kinds: []int{KindAnnouncement}, D: []string{"2110:0xdef"}}, 0},
	} {
		got, err := r.Query(ctx5(t), c.f)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != c.want {
			t.Errorf("%+v: %d events, want %d", c.f, len(got), c.want)
		}
	}
	// Each query closed its subscription
	eventually(t, "subscriptions closed", func() bool {
		_, subs := f.stats()
		return len(subs) == 1 && len(subs[0]) == 0
	})
}

// TestRelayDropsInvalid: an event whose signature or id is wrong, one that
// doesn't match what was asked, and a message over MaxMessageSize are all
// dropped, and the connection goes on.
func TestRelayDropsInvalid(t *testing.T) {
	f := newFakeRelay(t)
	key := testKey(t)
	p := PublicKeyHex(key)
	good := signed(t, key, KindGiftWrap, 100, []string{"p", p})
	badSig := signed(t, key, KindGiftWrap, 101, []string{"p", p})
	badSig.Sig = good.Sig
	badID := signed(t, key, KindGiftWrap, 102, []string{"p", p})
	badID.Content = "changed"
	f.push(good)
	f.push(badSig)
	f.push(badID)
	f.push(signed(t, key, KindGiftWrap, 103, []string{"p", strings.Repeat("ab", 32)}))
	f.mu.Lock()
	f.sendAll = true
	f.mu.Unlock()
	r := testConnect(t, f)

	got, err := r.Query(ctx5(t), Filter{Kinds: []int{KindGiftWrap}, P: []string{p}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != good.ID {
		t.Fatalf("got %d events", len(got))
	}

	s, err := r.Subscribe(ctx5(t), "live", Filter{Kinds: []int{KindGiftWrap}, P: []string{p}})
	if err != nil {
		t.Fatal(err)
	}
	next(t, s.Events()) // good, stored
	big := `["NOTICE","` + strings.Repeat("a", MaxMessageSize) + `"]`
	f.broadcast([]byte(big))
	f.broadcast([]byte(`not json`))
	later := signed(t, key, KindGiftWrap, 104, []string{"p", p})
	f.push(later)
	if ev := next(t, s.Events()); ev.ID != later.ID {
		t.Fatalf("got %s", ev.ID)
	}
	if r.Notice() != "" {
		t.Fatal("an oversized notice was read")
	}
	select {
	case <-r.Done():
		t.Fatalf("connection ended: %v", r.Err())
	default:
	}
}

func TestRelaySubscribeLive(t *testing.T) {
	f := newFakeRelay(t)
	key := testKey(t)
	p := PublicKeyHex(key)
	r := testConnect(t, f)
	s, err := r.Subscribe(ctx5(t), "inbox", Filter{Kinds: []int{KindGiftWrap}, P: []string{p}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Subscribe(ctx5(t), "inbox", Filter{}); !errors.Is(err, ErrSubID) {
		t.Fatalf("a second subscription under the same id: %v", err)
	}
	select {
	case <-s.EOSE():
	case <-time.After(5 * time.Second):
		t.Fatal("no EOSE")
	}
	// Published by someone else, on another connection
	other := testConnect(t, f)
	ev := signed(t, testKey(t), KindGiftWrap, 500, []string{"p", p})
	if err := other.Publish(ctx5(t), ev); err != nil {
		t.Fatal(err)
	}
	if got := next(t, s.Events()); got.ID != ev.ID {
		t.Fatal("wrong event")
	}
	other.Publish(ctx5(t), signed(t, key, KindGiftWrap, 501, []string{"p", strings.Repeat("cd", 32)}))
	none(t, s.Events(), 50*time.Millisecond)

	// The relay closing it ends it, with its reason
	f.broadcast([]byte(`["CLOSED","inbox","rate-limited: slow down"]`))
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("CLOSED didn't end the subscription")
	}
	if err := s.Err(); !errors.Is(err, ErrSubClosed) || !strings.Contains(err.Error(), "slow down") {
		t.Fatalf("CLOSED: %v", err)
	}

	// The connection's end ends every subscription
	s2, err := r.Subscribe(ctx5(t), "again", Filter{Kinds: []int{KindGiftWrap}})
	if err != nil {
		t.Fatal(err)
	}
	f.drop()
	select {
	case <-s2.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the connection's end didn't end the subscription")
	}
	if r.Err() == nil {
		t.Fatal("no error for the ended connection")
	}
	if err := r.Publish(ctx5(t), ev); err == nil {
		t.Fatal("published on an ended connection")
	}
}

func TestPoolDedup(t *testing.T) {
	f1, f2 := newFakeRelay(t), newFakeRelay(t)
	key := testKey(t)
	p := PublicKeyHex(key)
	both := signed(t, key, KindGiftWrap, 100, []string{"p", p})
	only1 := signed(t, key, KindGiftWrap, 101, []string{"p", p})
	only2 := signed(t, key, KindGiftWrap, 102, []string{"p", p})
	f1.push(both)
	f2.push(both)
	f1.push(only1)
	f2.push(only2)

	pool := testPool(t, f1, f2)
	got, err := pool.Query(ctx5(t), Filter{Kinds: []int{KindGiftWrap}, P: []string{p}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("query: %d events, want 3", len(got))
	}

	pool.Subscribe(Filter{Kinds: []int{KindGiftWrap}, P: []string{p}})
	ids := map[string]int{}
	for range 3 {
		ids[next(t, pool.Events()).ID]++
	}
	none(t, pool.Events(), 100*time.Millisecond)
	if ids[both.ID] != 1 || ids[only1.ID] != 1 || ids[only2.ID] != 1 {
		t.Fatalf("events %v", ids)
	}
	// Published once, delivered once, though both relays have it
	ev := signed(t, key, KindGiftWrap, 103, []string{"p", p})
	res, err := pool.Publish(ctx5(t), ev)
	if err != nil || len(res) != 2 || res[0].Err != nil || res[1].Err != nil {
		t.Fatalf("publish: %v %+v", err, res)
	}
	if next(t, pool.Events()).ID != ev.ID {
		t.Fatal("wrong event")
	}
	none(t, pool.Events(), 100*time.Millisecond)
}

func TestPoolPublishResults(t *testing.T) {
	f1, f2 := newFakeRelay(t), newFakeRelay(t)
	pool := testPool(t, f1, f2)
	key := testKey(t)

	f2.setReject("blocked: no")
	res, err := pool.Publish(ctx5(t), signed(t, key, KindGiftWrap, 1))
	if err != nil {
		t.Fatalf("one relay accepted: %v", err)
	}
	if res[0].Err != nil || !errors.Is(res[1].Err, ErrRejected) || res[1].URL != f2.url() {
		t.Fatalf("results %+v", res)
	}
	f1.setReject("blocked: no")
	if _, err := pool.Publish(ctx5(t), signed(t, key, KindGiftWrap, 2)); !errors.Is(err, ErrNoRelay) || !errors.Is(err, ErrRejected) {
		t.Fatalf("none accepted: %v", err)
	}
}

// TestPoolReconnect: the relay dropping the connection, the pool dials
// again and subscribes again, from a little before the last event seen.
func TestPoolReconnect(t *testing.T) {
	f := newFakeRelay(t)
	key := testKey(t)
	p := PublicKeyHex(key)
	var mu sync.Mutex
	var states []string
	pool, err := NewPool(PoolConfig{
		Relays:     []string{f.url()},
		insecure:   true,
		backoffMin: 20 * time.Millisecond,
		OnStatus: func(s RelayStatus) {
			mu.Lock()
			states = append(states, s.State)
			mu.Unlock()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	pool.Subscribe(Filter{Kinds: []int{KindGiftWrap}, P: []string{p}, Since: 10})
	first := signed(t, key, KindGiftWrap, 1_000_000, []string{"p", p})
	f.push(first)
	if next(t, pool.Events()).ID != first.ID {
		t.Fatal("wrong event")
	}

	f.drop()
	eventually(t, "reconnection", func() bool {
		total, subs := f.stats()
		return total == 2 && len(subs) == 1 && len(subs[0]) == 1
	})
	_, subs := f.stats()
	for _, filters := range subs[0] {
		want := int64(1_000_000) - int64(DefaultSlack/time.Second)
		if filters[0].Since != want || filters[0].P[0] != p {
			t.Fatalf("subscribed again with %+v, want since %d", filters[0], want)
		}
	}
	mu.Lock()
	seen := strings.Join(states, ",")
	mu.Unlock()
	if !strings.Contains(seen, StateError) {
		t.Errorf("states %s: the drop never showed", seen)
	}
	eventually(t, "connected", func() bool { return pool.Status()[0].State == StateConnected })

	// The stored event comes again, and is dropped as a repeat; a new one
	// comes through
	later := signed(t, key, KindGiftWrap, 1_000_001, []string{"p", p})
	f.push(later)
	if next(t, pool.Events()).ID != later.ID {
		t.Fatal("wrong event after reconnecting")
	}
}

// relayGoroutines lists the goroutines running this file's code under
// test, there being none once everything is closed.
func relayGoroutines() []string {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	var out []string
	for _, g := range strings.Split(string(buf), "\n\n") {
		if strings.Contains(g, "payreq.(*Relay)") || strings.Contains(g, "payreq.(*poolRelay)") ||
			strings.Contains(g, "payreq.(*Pool)") {
			out = append(out, g)
		}
	}
	return out
}

func TestPoolCloseStopsAll(t *testing.T) {
	f1, f2 := newFakeRelay(t), newFakeRelay(t)
	before := runtime.NumGoroutine()
	cfg := PoolConfig{Relays: []string{f1.url(), f2.url(), "ws://127.0.0.1:1"}, insecure: true, backoffMin: 20 * time.Millisecond}
	pool, err := NewPool(cfg)
	if err != nil {
		t.Fatal(err)
	}
	pool.Subscribe(Filter{Kinds: []int{KindGiftWrap}})
	eventually(t, "connected", func() bool {
		st := pool.Status()
		return st[0].State == StateConnected && st[1].State == StateConnected && st[2].State == StateError
	})
	// A publish waiting on the relay that never connects ends with Close
	ev := signed(t, testKey(t), KindGiftWrap, 1)
	done := make(chan error, 1)
	go func() {
		_, err := pool.Publish(context.Background(), ev)
		done <- err
	}()
	time.Sleep(20 * time.Millisecond)
	pool.Close()
	pool.Close()
	if err := <-done; err != nil {
		t.Fatalf("publish to two relays of three: %v", err)
	}
	for range pool.Events() { // what was buffered, then closed
	}
	for _, st := range pool.Status() {
		if st.State != StateClosed {
			t.Errorf("%s: %s after Close", st.URL, st.State)
		}
	}
	eventually(t, "goroutines to end", func() bool { return len(relayGoroutines()) == 0 })
	eventually(t, "the relays to see the connections closed", func() bool {
		_, s1 := f1.stats()
		_, s2 := f2.stats()
		return len(s1) == 0 && len(s2) == 0
	})
	eventually(t, "goroutine count", func() bool { return runtime.NumGoroutine() <= before })
}

// TestPoolsSeparateConnections: two accounts' pools never share a
// connection, and each connection carries only its account's inbox key.
func TestPoolsSeparateConnections(t *testing.T) {
	f := newFakeRelay(t)
	a, b := PublicKeyHex(testKey(t)), PublicKeyHex(testKey(t))
	pa, pb := testPool(t, f), testPool(t, f)
	pa.Subscribe(Filter{Kinds: []int{KindGiftWrap}, P: []string{a}})
	pb.Subscribe(Filter{Kinds: []int{KindGiftWrap}, P: []string{b}})
	eventually(t, "both subscribed", func() bool {
		_, subs := f.stats()
		return len(subs) == 2 && len(subs[0]) == 1 && len(subs[1]) == 1
	})
	total, subs := f.stats()
	if total != 2 {
		t.Fatalf("%d connections for two accounts", total)
	}
	keys := map[string]bool{}
	for _, conn := range subs {
		for _, filters := range conn {
			if len(filters) != 1 || len(filters[0].P) != 1 {
				t.Fatalf("a connection with %+v", filters)
			}
			keys[filters[0].P[0]] = true
		}
	}
	if !keys[a] || !keys[b] {
		t.Fatalf("inbox keys %v", keys)
	}

	// Replacing the subscription replaces it on the relay, not adds one
	pa.Subscribe(Filter{Kinds: []int{KindGiftWrap}, P: []string{a}, Since: 5})
	eventually(t, "resubscribed", func() bool {
		_, subs := f.stats()
		for _, conn := range subs {
			for _, filters := range conn {
				if filters[0].P[0] == a && filters[0].Since == 5 && len(conn) == 1 {
					return true
				}
			}
		}
		return false
	})
}

func TestFilterMatches(t *testing.T) {
	e := Event{ID: "i", PubKey: "k", CreatedAt: 10, Kind: 1059, Tags: [][]string{{"p", "x"}, {"d", "y"}, {"e"}}}
	for _, c := range []struct {
		f    Filter
		want bool
	}{
		{Filter{}, true},
		{Filter{Kinds: []int{1059}, P: []string{"z", "x"}}, true},
		{Filter{Kinds: []int{1}}, false},
		{Filter{P: []string{"y"}}, false},
		{Filter{D: []string{"y"}}, true},
		{Filter{Since: 10, Until: 10}, true},
		{Filter{Since: 11}, false},
		{Filter{Until: 9}, false},
		{Filter{IDs: []string{"j"}}, false},
		{Filter{Authors: []string{"k"}}, true},
	} {
		if got := c.f.Matches(&e); got != c.want {
			t.Errorf("%+v: %v", c.f, got)
		}
	}
}
