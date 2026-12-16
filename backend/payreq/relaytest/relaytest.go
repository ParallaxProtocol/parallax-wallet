// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

// Package relaytest is an in-process Nostr relay over TLS, for tests: just
// enough of NIP-01 (EVENT, REQ, CLOSE, OK, EOSE) for payment requests to
// go from one wallet to another through it.
package relaytest

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/payreq"
	"github.com/gorilla/websocket"
)

// Relay is the fake relay. URL is its wss:// address.
type Relay struct {
	URL    string
	srv    *httptest.Server
	mu     sync.Mutex
	events []payreq.Event
	subs   map[*conn]map[string][]payreq.Filter
}

type conn struct {
	mu sync.Mutex
	ws *websocket.Conn
}

func (c *conn) send(v any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.ws.WriteJSON(v)
}

// New starts a relay, stopped as the test ends.
func New(t testing.TB) *Relay {
	r := &Relay{subs: map[*conn]map[string][]payreq.Filter{}}
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	r.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ws, err := up.Upgrade(w, req, nil)
		if err != nil {
			return
		}
		c := &conn{ws: ws}
		r.mu.Lock()
		r.subs[c] = map[string][]payreq.Filter{}
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			delete(r.subs, c)
			r.mu.Unlock()
			ws.Close()
		}()
		for {
			_, data, err := ws.ReadMessage()
			if err != nil {
				return
			}
			r.handle(c, data)
		}
	}))
	t.Cleanup(r.srv.Close)
	r.URL = "wss://" + strings.TrimPrefix(r.srv.URL, "https://")
	return r
}

// Dial connects to the relay, trusting its certificate: a payreq.DialFunc.
func (r *Relay) Dial(ctx context.Context, relayURL string) (*websocket.Conn, error) {
	pool := r.srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	d := websocket.Dialer{TLSClientConfig: &tls.Config{RootCAs: pool}}
	return payreq.DialWith(ctx, &d, relayURL)
}

// Events are what the relay holds.
func (r *Relay) Events() []payreq.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]payreq.Event{}, r.events...)
}

func (r *Relay) handle(c *conn, data []byte) {
	var msg []json.RawMessage
	if json.Unmarshal(data, &msg) != nil || len(msg) < 2 {
		return
	}
	var typ string
	_ = json.Unmarshal(msg[0], &typ)
	switch typ {
	case "EVENT":
		var e payreq.Event
		if json.Unmarshal(msg[1], &e) != nil {
			return
		}
		if e.Verify() != nil {
			c.send([]any{"OK", e.ID, false, "invalid: bad signature"})
			return
		}
		r.mu.Lock()
		r.events = append(r.events, e)
		var live []func()
		for other, subs := range r.subs {
			for id, fs := range subs {
				for i := range fs {
					if fs[i].Matches(&e) {
						other, id := other, id
						live = append(live, func() { other.send([]any{"EVENT", id, e}) })
						break
					}
				}
			}
		}
		r.mu.Unlock()
		c.send([]any{"OK", e.ID, true, ""})
		for _, f := range live {
			f()
		}
	case "REQ":
		var id string
		_ = json.Unmarshal(msg[1], &id)
		var fs []payreq.Filter
		for _, raw := range msg[2:] {
			var f payreq.Filter
			if json.Unmarshal(raw, &f) == nil {
				fs = append(fs, f)
			}
		}
		r.mu.Lock()
		r.subs[c][id] = fs
		var stored []payreq.Event
		for _, e := range r.events {
			for i := range fs {
				if fs[i].Matches(&e) {
					stored = append(stored, e)
					break
				}
			}
		}
		r.mu.Unlock()
		for _, e := range stored {
			c.send([]any{"EVENT", id, e})
		}
		c.send([]any{"EOSE", id})
	case "CLOSE":
		var id string
		_ = json.Unmarshal(msg[1], &id)
		r.mu.Lock()
		delete(r.subs[c], id)
		r.mu.Unlock()
	}
}
