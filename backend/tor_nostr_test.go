// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

func TestNostrPurposes(t *testing.T) {
	if got := PurposeNostr("relay.example", "0xAbCd"); got != "nostr/relay.example/0xabcd" {
		t.Errorf("PurposeNostr: %s", got)
	}
	if got := PurposeNostrLookup("relay.example:444", "0xAbCd"); got != "nostr-lookup/relay.example:444/0xabcd" {
		t.Errorf("PurposeNostrLookup: %s", got)
	}
	seen := map[string]bool{}
	for _, p := range []string{
		PurposeNostr("a.example", "0xa"), PurposeNostr("b.example", "0xa"), PurposeNostr("a.example", "0xb"),
		PurposeNostrLookup("a.example", "0xa"), PurposeRelayer("a.example", "0xa"),
	} {
		if seen[p] {
			t.Fatalf("%s shares circuits with another purpose", p)
		}
		seen[p] = true
	}
}

// TestNostrOnionWithoutTor: with Tor off an onion relay is refused, its
// name never going to the system's resolver, by a dialer made while Tor
// was on too; with Tor on and not there, every relay fails, none is
// dialled directly.
func TestNostrOnionWithoutTor(t *testing.T) {
	tc := NewTorController(t.TempDir())
	defer tc.Close()
	dial := tc.NostrDialer("0xabc")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, u := range []string{"ws://abcdefghijklmnop.onion", "wss://ABCDEFGHIJKLMNOP.ONION./x"} {
		if _, err := dial(ctx, u); !errors.Is(err, errOnionWithoutTor) {
			t.Fatalf("%s with Tor off: %v", u, err)
		}
	}

	tc.Apply(GUIConfig{Tor: true, TorSystem: true, Proxy: closedPort(t)})
	deadline := time.Now().Add(5 * time.Second)
	for tc.Status().State == "starting" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	for _, u := range []string{"ws://abcdefghijklmnop.onion", "wss://relay.example"} {
		if _, err := dial(ctx, u); err == nil || errors.Is(err, errOnionWithoutTor) {
			t.Fatalf("%s with Tor on and not there: %v", u, err)
		}
	}
	tc.Apply(GUIConfig{})
	if _, err := dial(ctx, "ws://abcdefghijklmnop.onion"); !errors.Is(err, errOnionWithoutTor) {
		t.Fatalf("onion with Tor turned off since: %v", err)
	}
}

// socksConnect is what a client asked a SOCKS5 proxy for.
type socksConnect struct {
	user, pass string
	atyp       byte
	host       string
	port       int
}

// recordingSOCKS is a SOCKS5 proxy that answers Tor's probe, records each
// CONNECT, with its credentials, and refuses it.
func recordingSOCKS(t *testing.T) (string, func() []socksConnect) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	var mu sync.Mutex
	var got []socksConnect
	serve := func(c net.Conn) {
		defer c.Close()
		c.SetDeadline(time.Now().Add(5 * time.Second))
		var hdr [2]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return
		}
		methods := make([]byte, hdr[1])
		if _, err := io.ReadFull(c, methods); err != nil {
			return
		}
		var sc socksConnect
		if len(methods) == 1 { // the probe: no authentication
			c.Write([]byte{5, 0})
			return
		}
		c.Write([]byte{5, 2})
		readStr := func() string {
			var n [1]byte
			io.ReadFull(c, n[:])
			b := make([]byte, n[0])
			io.ReadFull(c, b)
			return string(b)
		}
		var ver [1]byte
		io.ReadFull(c, ver[:])
		sc.user, sc.pass = readStr(), readStr()
		c.Write([]byte{1, 0})
		var req [4]byte
		if _, err := io.ReadFull(c, req[:]); err != nil {
			return
		}
		sc.atyp = req[3]
		switch sc.atyp {
		case 3:
			sc.host = readStr()
		case 1:
			b := make([]byte, 4)
			io.ReadFull(c, b)
			sc.host = net.IP(b).String()
		}
		var port [2]byte
		io.ReadFull(c, port[:])
		sc.port = int(binary.BigEndian.Uint16(port[:]))
		mu.Lock()
		got = append(got, sc)
		mu.Unlock()
		c.Write([]byte{5, 2, 0, 1, 0, 0, 0, 0, 0, 0}) // not allowed
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go serve(c)
		}
	}()
	return l.Addr().String(), func() []socksConnect {
		mu.Lock()
		defer mu.Unlock()
		return append([]socksConnect{}, got...)
	}
}

// TestNostrThroughTor: with Tor on, a relay is dialled through its SOCKS
// port, the relay's name, not an address resolved here, going to Tor, with
// credentials of the (relay, account) pair's own.
func TestNostrThroughTor(t *testing.T) {
	socks, connects := recordingSOCKS(t)
	tc := NewTorController(t.TempDir())
	defer tc.Close()
	tc.Apply(GUIConfig{Tor: true, TorSystem: true, Proxy: socks})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := tc.Route(ctx); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		url  string
		host string
		port int
		pass string
	}{
		{"wss://Relay.Example", "Relay.Example", 443, "app/" + PurposeNostr("Relay.Example", "0xABC")},
		{"wss://relay.example:8443/x", "relay.example", 8443, "app/" + PurposeNostr("relay.example:8443", "0xabc")},
		{"ws://abcdefghijklmnop.onion", "abcdefghijklmnop.onion", 80, "app/" + PurposeNostrLookup("abcdefghijklmnop.onion", "0xabc")},
	}
	inbox, lookup := tc.NostrDialer("0xABC"), tc.NostrLookupDialer("0xABC")
	for i, c := range cases {
		d := inbox
		if i == 2 {
			d = lookup
		}
		if _, err := d(ctx, c.url); err == nil {
			t.Fatalf("%s: connected through a proxy that refuses", c.url)
		}
	}
	got := connects()
	if len(got) != len(cases) {
		t.Fatalf("%d connects through Tor, want %d", len(got), len(cases))
	}
	for i, c := range cases {
		g := got[i]
		if g.atyp != 3 || g.host != c.host || g.port != c.port {
			t.Errorf("%s: asked Tor for %d %s:%d, want the name %s:%d", c.url, g.atyp, g.host, g.port, c.host, c.port)
		}
		if g.user != "parallax-wallet" || g.pass != c.pass {
			t.Errorf("%s: credentials %s/%s, want %s", c.url, g.user, g.pass, c.pass)
		}
	}
}
