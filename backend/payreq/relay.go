// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

// Relays (spec §8.2, §8.3, §12.1): a minimal NIP-01 client over
// WebSocket, and a pool keeping one account's connections to its relays.
// Connections are dialled through a DialFunc the caller supplies, so the
// wallet can route each (relay, account) pair over Tor circuits of its own;
// nothing here picks a route by itself.

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

const (
	// MaxMessageSize is the largest relay message read. A larger one is
	// skipped, not buffered: nothing this package sends or awaits comes
	// near it (a gift wrap is a few KiB).
	MaxMessageSize = 256 << 10
	// MaxQueryEvents bounds the events one Query collects from one relay.
	MaxQueryEvents = 1000
	// PublishTimeout bounds how long a publish waits for the relay's OK
	// when the caller's context has no deadline of its own.
	PublishTimeout = 30 * time.Second
	// DefaultSlack is how far before the last event seen a subscription
	// asks again after reconnecting: gift wraps are dated up to 2 days in
	// the past (NIP-59, §8.1), so a wrap sent while the connection was
	// down may be older than anything already seen. Repeats are dropped.
	DefaultSlack = 2*24*time.Hour + time.Hour
)

const (
	// Through Tor a circuit can take a while to build
	dialTimeout  = 60 * time.Second
	writeTimeout = 30 * time.Second
	// A connection silent for readTimeout, pings unanswered, is dead
	pingInterval = 30 * time.Second
	readTimeout  = 90 * time.Second
	// Events waiting for a slow reader, per subscription and per pool.
	// Past that the connection's reads wait too: memory stays bounded and
	// the relay is slowed, nothing is dropped.
	subBuffer  = 256
	poolBuffer = 256
	// Event ids a pool remembers to drop repeats from other relays
	dedupSize = 8192
	// Reconnecting: after backoffMin at first, doubling to backoffMax; a
	// connection that lasted backoffReset starts over at backoffMin
	backoffMin   = time.Second
	backoffMax   = 5 * time.Minute
	backoffReset = 30 * time.Second
	maxNotice    = 200
)

var (
	ErrRelayURL      = errors.New("payreq: not a relay address (wss://, or ws:// for an onion service)")
	ErrRelayClosed   = errors.New("payreq: relay connection closed")
	ErrRejected      = errors.New("payreq: the relay rejected the event")
	ErrSubClosed     = errors.New("payreq: the relay closed the subscription")
	ErrSubID         = errors.New("payreq: invalid or duplicate subscription id")
	ErrNoFilter      = errors.New("payreq: a subscription needs a filter")
	ErrTooMany       = errors.New("payreq: the relay sent more events than a query takes")
	ErrNotConnected  = errors.New("payreq: not connected to the relay")
	ErrNoRelay       = errors.New("payreq: no relay accepted the event")
	ErrNoRelays      = errors.New("payreq: no relays")
	ErrPoolClosed    = errors.New("payreq: relay pool closed")
	ErrOnionDirect   = errors.New("payreq: an onion relay can't be reached without Tor")
	errPublishNoWait = errors.New("payreq: no answer from the relay")
)

// DialFunc opens a WebSocket to relayURL. The wallet's dials through Tor
// on circuits of the (relay, account) pair's own (backend/tor.go).
type DialFunc func(ctx context.Context, relayURL string) (*websocket.Conn, error)

// DirectDialer dials relayURL directly, for use with Tor off and in tests.
// It refuses an onion relay, whose name would go to the system's resolver.
func DirectDialer(ctx context.Context, relayURL string) (*websocket.Conn, error) {
	if u, err := url.Parse(relayURL); err == nil && isOnion(u.Hostname()) {
		return nil, ErrOnionDirect
	}
	d := websocket.Dialer{
		HandshakeTimeout: dialTimeout,
		NetDialContext:   (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
	}
	return DialWith(ctx, &d, relayURL)
}

// DialWith dials relayURL with d, closing the handshake's response.
func DialWith(ctx context.Context, d *websocket.Dialer, relayURL string) (*websocket.Conn, error) {
	conn, resp, err := d.DialContext(ctx, relayURL, nil)
	if resp != nil && resp.Body != nil {
		resp.Body.Close()
	}
	if err != nil {
		return nil, err
	}
	return conn, nil
}

func isOnion(host string) bool {
	return strings.HasSuffix(strings.TrimSuffix(strings.ToLower(host), "."), ".onion")
}

// Filter is a NIP-01 subscription filter, the part of it this package uses.
type Filter struct {
	IDs     []string `json:"ids,omitempty"`
	Authors []string `json:"authors,omitempty"`
	Kinds   []int    `json:"kinds,omitempty"`
	P       []string `json:"#p,omitempty"`
	D       []string `json:"#d,omitempty"`
	Since   int64    `json:"since,omitempty"`
	Until   int64    `json:"until,omitempty"`
	Limit   int      `json:"limit,omitempty"`
}

// Matches is whether e is one f asks for. Events a relay sends are checked
// with it too: one that doesn't match isn't what was asked for.
func (f *Filter) Matches(e *Event) bool {
	if len(f.IDs) > 0 && !slices.Contains(f.IDs, e.ID) ||
		len(f.Authors) > 0 && !slices.Contains(f.Authors, e.PubKey) ||
		len(f.Kinds) > 0 && !slices.Contains(f.Kinds, e.Kind) ||
		f.Since != 0 && e.CreatedAt < f.Since ||
		f.Until != 0 && e.CreatedAt > f.Until {
		return false
	}
	return tagMatches(e, "p", f.P) && tagMatches(e, "d", f.D)
}

func tagMatches(e *Event, name string, values []string) bool {
	if len(values) == 0 {
		return true
	}
	for _, t := range e.Tags {
		if len(t) >= 2 && t[0] == name && slices.Contains(values, t[1]) {
			return true
		}
	}
	return false
}

func matchesAny(filters []Filter, e *Event) bool {
	for i := range filters {
		if filters[i].Matches(e) {
			return true
		}
	}
	return false
}

// Relay is one WebSocket connection to a relay. It is safe for concurrent
// use; once the connection ends it stays ended (Done), and a Pool dials
// again.
type Relay struct {
	url  string
	conn *websocket.Conn

	writeMu sync.Mutex

	mu     sync.Mutex
	subs   map[string]*Subscription
	oks    map[string][]chan okReply
	notice string
	err    error

	done      chan struct{} // closed as the connection ends
	quit      chan struct{} // closed by Close
	closeOnce sync.Once
	wg        sync.WaitGroup
}

type okReply struct {
	ok  bool
	msg string
}

// Connect dials relayURL, which must be a ValidRelay, with dial.
func Connect(ctx context.Context, relayURL string, dial DialFunc) (*Relay, error) {
	return connect(ctx, relayURL, dial, false)
}

// connect is Connect; insecure lets tests reach a ws:// relay on this
// computer, which ValidRelay rightly refuses.
func connect(ctx context.Context, relayURL string, dial DialFunc, insecure bool) (*Relay, error) {
	if !ValidRelay(relayURL) && !(insecure && strings.HasPrefix(relayURL, "ws://")) {
		return nil, ErrRelayURL
	}
	if dial == nil {
		dial = DirectDialer
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	conn, err := dial(ctx, relayURL)
	if err != nil {
		return nil, err
	}
	r := &Relay{
		url:  relayURL,
		conn: conn,
		subs: make(map[string]*Subscription),
		oks:  make(map[string][]chan okReply),
		done: make(chan struct{}),
		quit: make(chan struct{}),
	}
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(readTimeout))
	})
	r.wg.Add(2)
	go r.readLoop()
	go r.pingLoop()
	return r, nil
}

// URL is the relay's address.
func (r *Relay) URL() string { return r.url }

// Done is closed once the connection has ended.
func (r *Relay) Done() <-chan struct{} { return r.done }

// Err is why the connection ended, nil while it lasts.
func (r *Relay) Err() error {
	select {
	case <-r.done:
	default:
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.err
}

// Notice is the relay's last NOTICE, cut short.
func (r *Relay) Notice() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.notice
}

// Close ends the connection and waits for its goroutines.
func (r *Relay) Close() error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		if r.err == nil {
			r.err = ErrRelayClosed
		}
		r.mu.Unlock()
		close(r.quit)
		r.conn.WriteControl(websocket.CloseMessage,
			websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""), time.Now().Add(time.Second))
		r.conn.Close()
	})
	r.wg.Wait()
	return nil
}

func (r *Relay) readLoop() {
	defer r.wg.Done()
	err := r.read()
	r.mu.Lock()
	if r.err == nil {
		r.err = err
	}
	err = r.err
	subs := r.subs
	r.subs = nil
	r.mu.Unlock()
	close(r.done)
	r.conn.Close()
	for _, s := range subs {
		s.end(err)
	}
}

func (r *Relay) read() error {
	for {
		r.conn.SetReadDeadline(time.Now().Add(readTimeout))
		typ, rd, err := r.conn.NextReader()
		if err != nil {
			return err
		}
		if typ != websocket.TextMessage {
			continue // the next read skips it
		}
		data, err := io.ReadAll(io.LimitReader(rd, MaxMessageSize+1))
		if err != nil {
			return err
		}
		if len(data) > MaxMessageSize {
			continue // too large: the rest is skipped, not kept
		}
		r.handle(data)
	}
}

func (r *Relay) pingLoop() {
	defer r.wg.Done()
	t := time.NewTicker(pingInterval)
	defer t.Stop()
	for {
		select {
		case <-r.done:
			return
		case <-t.C:
			r.conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout))
		}
	}
}

// handle acts on one relay message. Anything malformed is ignored.
func (r *Relay) handle(data []byte) {
	var msg []json.RawMessage
	if json.Unmarshal(data, &msg) != nil || len(msg) < 2 {
		return
	}
	var label, first string
	if json.Unmarshal(msg[0], &label) != nil || json.Unmarshal(msg[1], &first) != nil {
		return
	}
	switch label {
	case "EVENT":
		var ev Event
		if len(msg) < 3 || json.Unmarshal(msg[2], &ev) != nil {
			return
		}
		r.deliver(first, ev)
	case "EOSE":
		if s := r.sub(first); s != nil {
			s.eoseOnce.Do(func() { close(s.eose) })
		}
	case "CLOSED":
		var reason string
		if len(msg) >= 3 {
			json.Unmarshal(msg[2], &reason)
		}
		r.mu.Lock()
		s := r.subs[first]
		delete(r.subs, first)
		r.mu.Unlock()
		if s != nil {
			s.end(fmt.Errorf("%w: %s", ErrSubClosed, cut(reason)))
		}
	case "OK":
		var ok bool
		var reason string
		if len(msg) < 3 || json.Unmarshal(msg[2], &ok) != nil {
			return
		}
		if len(msg) >= 4 {
			json.Unmarshal(msg[3], &reason)
		}
		r.mu.Lock()
		waiters := r.oks[first]
		delete(r.oks, first)
		r.mu.Unlock()
		for _, ch := range waiters {
			ch <- okReply{ok: ok, msg: reason}
		}
	case "NOTICE":
		r.mu.Lock()
		r.notice = cut(first)
		r.mu.Unlock()
	}
}

// cut makes relay text safe and short enough to show or log.
func cut(s string) string {
	s = SafeMemo(s)
	if len(s) > maxNotice {
		s = strings.ToValidUTF8(s[:maxNotice], "")
	}
	return s
}

func (r *Relay) sub(id string) *Subscription {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.subs[id]
}

// deliver passes ev to its subscription if it is genuine and asked for.
// A slow reader holds up the connection's reads rather than letting
// events pile up.
func (r *Relay) deliver(subID string, ev Event) {
	s := r.sub(subID)
	if s == nil || ev.Verify() != nil || !matchesAny(s.filters, &ev) {
		return
	}
	select {
	case s.events <- ev:
	case <-s.done:
	case <-r.quit:
	}
}

// write sends v as one text message, by ctx's deadline and at most
// writeTimeout. A failed write ends the connection: it's in an unknown
// state.
func (r *Relay) write(ctx context.Context, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-r.done:
		return r.Err()
	default:
	}
	deadline := time.Now().Add(writeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	r.writeMu.Lock()
	defer r.writeMu.Unlock()
	r.conn.SetWriteDeadline(deadline)
	if err := r.conn.WriteMessage(websocket.TextMessage, bytes.TrimSuffix(buf.Bytes(), []byte("\n"))); err != nil {
		r.conn.Close()
		return err
	}
	return nil
}

// Publish sends ev and waits for the relay's OK: an error if it refuses
// (ErrRejected, with its reason), doesn't answer by ctx's deadline (at
// most PublishTimeout without one), or the connection ends.
func (r *Relay) Publish(ctx context.Context, ev Event) error {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, PublishTimeout)
		defer cancel()
	}
	ch := make(chan okReply, 1)
	r.mu.Lock()
	if r.subs == nil { // ended
		r.mu.Unlock()
		return r.Err()
	}
	r.oks[ev.ID] = append(r.oks[ev.ID], ch)
	r.mu.Unlock()
	defer r.dropWaiter(ev.ID, ch)

	if err := r.write(ctx, []any{"EVENT", ev}); err != nil {
		return err
	}
	select {
	case rep := <-ch:
		if !rep.ok {
			return fmt.Errorf("%w: %s", ErrRejected, cut(rep.msg))
		}
		return nil
	case <-r.done:
		return r.Err()
	case <-ctx.Done():
		return fmt.Errorf("%w: %v", errPublishNoWait, ctx.Err())
	}
}

func (r *Relay) dropWaiter(id string, ch chan okReply) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := slices.DeleteFunc(r.oks[id], func(c chan okReply) bool { return c == ch })
	if len(w) == 0 {
		delete(r.oks, id)
	} else {
		r.oks[id] = w
	}
}

// Subscription is one REQ on a relay. Its events come on Events, already
// checked (id, signature, filters); EOSE is closed once the relay has sent
// what it had stored. It lasts until Close, the relay's CLOSED or the
// connection's end, which close Done; Err then says why.
type Subscription struct {
	ID      string
	filters []Filter
	relay   *Relay

	events   chan Event
	eose     chan struct{}
	eoseOnce sync.Once
	done     chan struct{}
	endOnce  sync.Once
	err      error
}

func (s *Subscription) Events() <-chan Event  { return s.events }
func (s *Subscription) EOSE() <-chan struct{} { return s.eose }
func (s *Subscription) Done() <-chan struct{} { return s.done }
func (s *Subscription) Filters() []Filter     { return slices.Clone(s.filters) }
func (s *Subscription) end(err error)         { s.endOnce.Do(func() { s.err = err; close(s.done) }) }
func (s *Subscription) ended() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// Err is why the subscription ended, nil while it lasts.
func (s *Subscription) Err() error {
	if !s.ended() {
		return nil
	}
	return s.err
}

// Close ends the subscription, telling the relay (CLOSE).
func (s *Subscription) Close() {
	r := s.relay
	r.mu.Lock()
	mine := r.subs[s.ID] == s
	if mine {
		delete(r.subs, s.ID)
	}
	r.mu.Unlock()
	s.end(ErrRelayClosed)
	if mine {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		r.write(ctx, []any{"CLOSE", s.ID})
		cancel()
	}
}

// Subscribe sends a REQ for filters under id; ctx bounds sending it.
func (r *Relay) Subscribe(ctx context.Context, id string, filters ...Filter) (*Subscription, error) {
	if id == "" || len(id) > 64 {
		return nil, ErrSubID
	}
	if len(filters) == 0 {
		return nil, ErrNoFilter
	}
	s := &Subscription{
		ID:      id,
		filters: slices.Clone(filters),
		relay:   r,
		events:  make(chan Event, subBuffer),
		eose:    make(chan struct{}),
		done:    make(chan struct{}),
	}
	r.mu.Lock()
	if r.subs == nil {
		r.mu.Unlock()
		return nil, r.Err()
	}
	if _, dup := r.subs[id]; dup {
		r.mu.Unlock()
		return nil, ErrSubID
	}
	r.subs[id] = s
	r.mu.Unlock()
	req := make([]any, 0, 2+len(filters))
	req = append(req, "REQ", id)
	for _, f := range filters {
		req = append(req, f)
	}
	if err := r.write(ctx, req); err != nil {
		r.mu.Lock()
		if r.subs != nil && r.subs[id] == s {
			delete(r.subs, id)
		}
		r.mu.Unlock()
		s.end(err)
		return nil, err
	}
	return s, nil
}

// Query asks for the stored events matching filters: it subscribes, takes
// what comes until EOSE, and closes the subscription. More than
// MaxQueryEvents gives those taken with ErrTooMany.
func (r *Relay) Query(ctx context.Context, filters ...Filter) ([]Event, error) {
	s, err := r.Subscribe(ctx, newSubID(), filters...)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var out []Event
	take := func(ev Event) error {
		if len(out) >= MaxQueryEvents {
			return ErrTooMany
		}
		out = append(out, ev)
		return nil
	}
	for {
		select {
		case ev := <-s.events:
			if err := take(ev); err != nil {
				return out, err
			}
		case <-s.eose:
			// Events before EOSE are all in the buffer by now: the
			// read loop sent them before closing it
			for {
				select {
				case ev := <-s.events:
					if err := take(ev); err != nil {
						return out, err
					}
				default:
					return out, nil
				}
			}
		case <-s.done:
			return out, s.Err()
		case <-ctx.Done():
			return out, ctx.Err()
		}
	}
}

// newSubID is a random subscription id: nothing in it links one
// connection's subscriptions to another's.
func newSubID() string {
	var b [8]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// Relay states, as RelayStatus gives them.
const (
	StateConnecting = "connecting"
	StateConnected  = "connected"
	StateError      = "error"
	StateClosed     = "closed"
)

// RelayStatus is how a pool's connection to one relay is doing, for the
// UI.
type RelayStatus struct {
	URL   string `json:"url"`
	State string `json:"state"`
	// Error is why the last connection failed or ended, in State "error"
	Error string `json:"error,omitempty"`
	// Notice is the relay's last NOTICE
	Notice string `json:"notice,omitempty"`
}

// PublishResult is one relay's answer to a pool's publish.
type PublishResult struct {
	URL string
	Err error
}

// PoolConfig sets up a Pool.
type PoolConfig struct {
	// Relays are the relays' addresses, each a ValidRelay
	Relays []string
	// Dial opens each connection, DirectDialer when nil. One Pool serves
	// one account: the wallet's dialer isolates its circuits by
	// (relay, account).
	Dial DialFunc
	// Slack is how far before the last event seen a subscription asks
	// again after reconnecting, DefaultSlack when 0
	Slack time.Duration
	// OnStatus, if set, hears each change of a relay's status. It is
	// called without locks held, and must not block for long.
	OnStatus func(RelayStatus)

	// Tests only: allow ws:// relays, and a shorter backoff
	insecure   bool
	backoffMin time.Duration
}

// Pool keeps one account's connections to its relays: one WebSocket per
// relay, dialled again with backoff when it fails, its subscription
// renewed on each. The spec forbids several inbox keys on one connection
// or subscription (§8.2): use a Pool per account, never one for several.
type Pool struct {
	cfg     PoolConfig
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	workers []*poolRelay
	events  chan Event

	mu      sync.Mutex
	filters []Filter // the live subscription's, nil for none
	seen    map[string]struct{}
	order   []string // seen's ids, oldest first, as a ring
	next    int

	closeOnce sync.Once
}

type poolRelay struct {
	p      *Pool
	url    string
	resub  chan struct{} // the subscription changed
	status RelayStatus

	mu       sync.Mutex
	conn     *Relay
	changed  chan struct{} // closed and replaced as conn changes
	lastSeen int64         // newest created_at seen live from this relay
}

// NewPool starts connecting to cfg's relays. It fails on a relay address
// that isn't valid, or none.
func NewPool(cfg PoolConfig) (*Pool, error) {
	if len(cfg.Relays) == 0 {
		return nil, ErrNoRelays
	}
	if cfg.Dial == nil {
		cfg.Dial = DirectDialer
	}
	if cfg.Slack == 0 {
		cfg.Slack = DefaultSlack
	}
	if cfg.backoffMin == 0 {
		cfg.backoffMin = backoffMin
	}
	urls := make([]string, 0, len(cfg.Relays))
	for _, u := range cfg.Relays {
		if !ValidRelay(u) && !(cfg.insecure && strings.HasPrefix(u, "ws://")) {
			return nil, fmt.Errorf("%w: %q", ErrRelayURL, u)
		}
		if !slices.Contains(urls, u) {
			urls = append(urls, u)
		}
	}
	cfg.Relays = urls
	ctx, cancel := context.WithCancel(context.Background())
	p := &Pool{
		cfg:    cfg,
		ctx:    ctx,
		cancel: cancel,
		events: make(chan Event, poolBuffer),
		seen:   make(map[string]struct{}),
		order:  make([]string, dedupSize),
	}
	for _, u := range urls {
		w := &poolRelay{
			p:       p,
			url:     u,
			resub:   make(chan struct{}, 1),
			changed: make(chan struct{}),
			status:  RelayStatus{URL: u, State: StateConnecting},
		}
		p.workers = append(p.workers, w)
	}
	p.wg.Add(len(p.workers))
	for _, w := range p.workers {
		go w.run()
	}
	return p, nil
}

// Events are the live subscription's events from every relay, each once
// (by id, within the last dedupSize). It is closed by Close.
func (p *Pool) Events() <-chan Event { return p.events }

// Subscribe sets the pool's one live subscription, on every relay, now and
// after each reconnection; it replaces the last. Nil filters stop it.
func (p *Pool) Subscribe(filters ...Filter) {
	p.mu.Lock()
	p.filters = slices.Clone(filters)
	p.mu.Unlock()
	for _, w := range p.workers {
		select {
		case w.resub <- struct{}{}:
		default:
		}
	}
}

// Status is each relay's status, in the order configured.
func (p *Pool) Status() []RelayStatus {
	out := make([]RelayStatus, len(p.workers))
	for i, w := range p.workers {
		w.mu.Lock()
		out[i] = w.status
		w.mu.Unlock()
	}
	return out
}

// Close disconnects from every relay and waits for the pool's goroutines,
// then closes Events.
func (p *Pool) Close() {
	p.closeOnce.Do(func() {
		p.cancel()
		p.wg.Wait()
		close(p.events)
	})
}

// Publish sends ev to every relay, waiting for each to be connected and
// answer as long as ctx allows (PublishTimeout without a deadline). It
// succeeds if at least one accepted; the results say how each answered.
func (p *Pool) Publish(ctx context.Context, ev Event) ([]PublishResult, error) {
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, PublishTimeout)
		defer cancel()
	}
	res := make([]PublishResult, len(p.workers))
	var wg sync.WaitGroup
	for i, w := range p.workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res[i] = PublishResult{URL: w.url, Err: ErrNotConnected}
			r, err := w.wait(ctx)
			if err != nil {
				res[i].Err = err
				return
			}
			res[i].Err = r.Publish(ctx, ev)
		}()
	}
	wg.Wait()
	errs := []error{ErrNoRelay}
	for _, r := range res {
		if r.Err == nil {
			return res, nil
		}
		errs = append(errs, fmt.Errorf("%s: %w", r.URL, r.Err))
	}
	return res, errors.Join(errs...)
}

// Query asks every relay for its stored events matching filters, waiting
// for connections as long as ctx allows, and gives them merged, each once.
// It fails only if every relay did.
func (p *Pool) Query(ctx context.Context, filters ...Filter) ([]Event, error) {
	type answer struct {
		events []Event
		err    error
	}
	answers := make([]answer, len(p.workers))
	var wg sync.WaitGroup
	for i, w := range p.workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := w.wait(ctx)
			if err != nil {
				answers[i].err = err
				return
			}
			answers[i].events, answers[i].err = r.Query(ctx, filters...)
		}()
	}
	wg.Wait()
	var out []Event
	ids := make(map[string]struct{})
	var errs []error
	ok := false
	for i, a := range answers {
		if a.err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.workers[i].url, a.err))
		}
		if a.err == nil || errors.Is(a.err, ErrTooMany) {
			ok = true
		}
		for _, ev := range a.events {
			if _, dup := ids[ev.ID]; !dup {
				ids[ev.ID] = struct{}{}
				out = append(out, ev)
			}
		}
	}
	if !ok {
		return out, errors.Join(errs...)
	}
	return out, nil
}

// firstSeen records id, reporting whether it is new.
func (p *Pool) firstSeen(id string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, dup := p.seen[id]; dup {
		return false
	}
	if old := p.order[p.next]; old != "" {
		delete(p.seen, old)
	}
	p.order[p.next] = id
	p.next = (p.next + 1) % len(p.order)
	p.seen[id] = struct{}{}
	return true
}

// wait returns the relay's connection once there is one, as long as ctx
// allows.
func (w *poolRelay) wait(ctx context.Context) (*Relay, error) {
	for {
		w.mu.Lock()
		r, changed := w.conn, w.changed
		w.mu.Unlock()
		if r != nil {
			select {
			case <-r.Done():
			default:
				return r, nil
			}
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %v", ErrNotConnected, ctx.Err())
		case <-w.p.ctx.Done():
			return nil, ErrPoolClosed
		}
	}
}

func (w *poolRelay) setConn(r *Relay) {
	w.mu.Lock()
	w.conn = r
	close(w.changed)
	w.changed = make(chan struct{})
	w.mu.Unlock()
}

func (w *poolRelay) setStatus(state string, err error) {
	w.mu.Lock()
	w.status.State = state
	w.status.Error = ""
	if err != nil {
		w.status.Error = cut(err.Error())
	}
	if w.conn != nil {
		w.status.Notice = w.conn.Notice()
	}
	st := w.status
	w.mu.Unlock()
	if fn := w.p.cfg.OnStatus; fn != nil {
		fn(st)
	}
}

// run keeps the relay connected until the pool closes: dialling, serving
// the connection, and waiting a growing, jittered while after each
// failure, so that many clients don't all come back at once.
func (w *poolRelay) run() {
	defer w.p.wg.Done()
	ctx := w.p.ctx
	backoff := w.p.cfg.backoffMin
	for {
		w.setStatus(StateConnecting, nil)
		r, err := connect(ctx, w.url, w.p.cfg.Dial, w.p.cfg.insecure)
		if err == nil {
			start := time.Now()
			w.setConn(r)
			w.setStatus(StateConnected, nil)
			err = w.serve(r)
			r.Close()
			w.setConn(nil)
			if time.Since(start) >= backoffReset {
				backoff = w.p.cfg.backoffMin
			}
		}
		if ctx.Err() != nil {
			w.setStatus(StateClosed, nil)
			return
		}
		w.setStatus(StateError, err)
		wait := backoff/2 + mrand.N(backoff/2+1)
		backoff = min(2*backoff, backoffMax)
		select {
		case <-ctx.Done():
			w.setStatus(StateClosed, nil)
			return
		case <-time.After(wait):
		}
	}
}

// serve keeps the pool's subscription on r, forwarding its events, until
// r ends or the pool closes. A subscription the relay closes ends the
// connection too, to be tried again after the backoff.
func (w *poolRelay) serve(r *Relay) error {
	ctx := w.p.ctx
	var sub *Subscription
	var events <-chan Event
	var subDone <-chan struct{}
	resubscribe := func() error {
		if sub != nil {
			sub.Close()
			sub, events, subDone = nil, nil, nil
		}
		w.p.mu.Lock()
		filters := slices.Clone(w.p.filters)
		w.p.mu.Unlock()
		if len(filters) == 0 {
			return nil
		}
		// Seen events before: ask from a little before the newest
		w.mu.Lock()
		last := w.lastSeen
		w.mu.Unlock()
		if last > 0 {
			since := last - int64(w.p.cfg.Slack/time.Second)
			for i := range filters {
				filters[i].Since = max(filters[i].Since, since)
			}
		}
		s, err := r.Subscribe(ctx, newSubID(), filters...)
		if err != nil {
			return err
		}
		sub, events, subDone = s, s.Events(), s.Done()
		return nil
	}
	defer func() {
		if sub != nil {
			sub.Close()
		}
	}()
	if err := resubscribe(); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.Done():
			return r.Err()
		case <-w.resub:
			if err := resubscribe(); err != nil {
				return err
			}
		case <-subDone:
			return sub.Err()
		case ev := <-events:
			w.mu.Lock()
			w.lastSeen = max(w.lastSeen, ev.CreatedAt)
			w.mu.Unlock()
			if !w.p.firstSeen(ev.ID) {
				continue
			}
			select {
			case w.p.events <- ev:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}
