package backend

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestApplyTorRoute checks that the Tor switch puts the node behind Tor:
// its peers through the SOCKS port, its onion service through the control
// port, no NAT mapping, and its listener on the loopback interface only.
func TestApplyTorRoute(t *testing.T) {
	g := defaultGUIConfig()
	g.DataDir = t.TempDir()
	g.Tor = true
	g.OnionProxy = "127.0.0.1:9999"
	nodeCfg, _, err := buildConfigs(g)
	if err != nil {
		t.Fatal(err)
	}
	route := torRoute{SOCKS: "127.0.0.1:40001", Control: "127.0.0.1:40002"}
	if err := applyTorRoute(g, route, &nodeCfg.P2P); err != nil {
		t.Fatal(err)
	}
	p := nodeCfg.P2P
	if p.ProxyAddr != route.SOCKS || p.OnionProxyAddr != "" || p.TorControlAddr != route.Control || p.TorPassword != "" {
		t.Errorf("route not applied: proxy %q onion %q control %q", p.ProxyAddr, p.OnionProxyAddr, p.TorControlAddr)
	}
	if p.NAT != nil {
		t.Errorf("NAT mapping left on: %v", p.NAT)
	}
	if p.ListenAddr != "127.0.0.1:32110" {
		t.Errorf("listener on %q, want the loopback interface", p.ListenAddr)
	}
	if !p.ListenOnion || len(p.OnlyNet) != 0 {
		t.Errorf("onion service %v, only %v: want the service, every network", p.ListenOnion, p.OnlyNet)
	}

	g.TorOnionOnly = true
	if err := applyTorRoute(g, route, &nodeCfg.P2P); err != nil {
		t.Fatal(err)
	}
	if strings.Join(nodeCfg.P2P.OnlyNet, ",") != "onion" {
		t.Errorf("onion only dials %v", nodeCfg.P2P.OnlyNet)
	}
}

// fakeSOCKS answers a SOCKS5 greeting as Tor does, then closes; it returns
// its address.
func fakeSOCKS(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			var hello [3]byte
			if _, err := io.ReadFull(c, hello[:]); err == nil {
				c.Write([]byte{5, 0})
			}
			c.Close()
		}
	}()
	return l.Addr().String()
}

// closedPort is a loopback address nothing listens on.
func closedPort(t *testing.T) string {
	t.Helper()
	addr, err := torPort()
	if err != nil {
		t.Fatal(err)
	}
	return addr
}

// TestTorSystem checks the Tor on this computer: found at the SOCKS port
// the settings name, with the control port they name, and failed, at
// once, where none answers.
func TestTorSystem(t *testing.T) {
	socks := fakeSOCKS(t)
	tc := NewTorController(t.TempDir())
	defer tc.Close()
	tc.Apply(GUIConfig{Tor: true, TorSystem: true, Proxy: socks, TorControl: "127.0.0.1:9", TorPassword: "pw"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	route, err := tc.Route(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if route != (torRoute{SOCKS: socks, Control: "127.0.0.1:9", Password: "pw"}) {
		t.Errorf("route %+v", route)
	}
	if st := tc.Status(); st.State != "ready" || !st.Enabled || !st.System || st.SOCKS != socks {
		t.Errorf("status %+v", st)
	}

	tc.Apply(GUIConfig{Tor: true, TorSystem: true, Proxy: closedPort(t)})
	if _, err := tc.Route(ctx); err == nil {
		t.Fatal("route to a Tor that isn't there")
	}
	if st := tc.Status(); st.State != "failed" || st.Reason != "notFound" {
		t.Errorf("status %+v, want failed, not found", st)
	}

	tc.Apply(GUIConfig{})
	if _, err := tc.Route(ctx); err != errTorOff {
		t.Errorf("route with the switch off: %v", err)
	}
	if st := tc.Status(); st.State != "off" || st.Enabled {
		t.Errorf("status %+v, want off", st)
	}
}

// TestTorHTTPFailsClosed checks that with the switch on and Tor not
// there, the app's requests fail rather than go out directly, and go
// directly again with it off.
func TestTorHTTPFailsClosed(t *testing.T) {
	var direct int
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { direct++ })}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	defer srv.Close()
	url := "http://" + l.Addr().String() + "/"

	tc := NewTorController(t.TempDir())
	defer tc.Close()
	hc := tc.HTTPClient(PurposeAssistant, 0)
	tc.Apply(GUIConfig{Tor: true, TorSystem: true, Proxy: closedPort(t)})
	// The first look for Tor runs in the background: wait for its answer
	deadline := time.Now().Add(5 * time.Second)
	for tc.Status().State == "starting" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if resp, err := hc.Get(url); err == nil {
		resp.Body.Close()
		t.Fatal("request went out with Tor on and not there")
	}
	if direct != 0 {
		t.Fatalf("%d requests reached the server directly", direct)
	}

	tc.Apply(GUIConfig{})
	resp, err := hc.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if direct != 1 {
		t.Errorf("%d requests with Tor off, want 1", direct)
	}
}

// TestTorChangedStatus checks that the peers setting shows with the switch off.
func TestTorChangedStatus(t *testing.T) {
	tc := NewTorController(t.TempDir())
	defer tc.Close()
	tc.Apply(GUIConfig{TorOnionOnly: true})
	if st := tc.Status(); st.State != "off" || !st.OnionOnly {
		t.Errorf("status %+v, want off and onion only", st)
	}
}

// TestTorBundled runs a real Tor, PARALLAX_TOR_BIN (make tor puts one in
// build/backend/<os>-<arch>/tor), and asks the Tor Project through it
// whether the request came over Tor. It needs the network, so it runs only
// when given one.
func TestTorBundled(t *testing.T) {
	bin := os.Getenv("PARALLAX_TOR_BIN")
	if bin == "" {
		t.Skip("PARALLAX_TOR_BIN not set")
	}
	tc := NewTorController(t.TempDir())
	tc.bin = bin
	defer tc.Close()
	tc.Apply(GUIConfig{Tor: true})
	ctx, cancel := context.WithTimeout(context.Background(), torReadyTimeout)
	defer cancel()
	if _, err := tc.Route(ctx); err != nil {
		t.Fatal(err)
	}
	resp, err := tc.HTTPClient(PurposeAssistant, 0).Get("https://check.torproject.org/api/ip")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), `"IsTor":true`) {
		t.Errorf("not over Tor: %s", body)
	}
	if st := tc.Status(); st.State != "ready" || st.System || st.Progress != 100 {
		t.Errorf("status %+v", st)
	}
	// Stopped, its process is gone and the switch reads off
	tc.Apply(GUIConfig{})
	if st := tc.Status(); st.State != "off" {
		t.Errorf("status %+v after stopping", st)
	}
}

// TestTorVersion checks that the shipped Tor's version is read from what
// tor --version says, and that a missing Tor or one that won't say gives
// none.
func TestTorVersion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for tor")
	}
	dir := t.TempDir()
	fake := filepath.Join(dir, "tor")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\necho 'Tor version 0.4.9.14.'\necho 'This build of Tor is covered by the GNU General Public License'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := torVersion(fake); got != "0.4.9.14" {
		t.Fatalf("torVersion = %q, want 0.4.9.14", got)
	}
	if got := torVersion(""); got != "" {
		t.Fatalf("torVersion(none) = %q", got)
	}
	mute := filepath.Join(dir, "mute")
	if err := os.WriteFile(mute, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := torVersion(mute); got != "" {
		t.Fatalf("torVersion(failing) = %q", got)
	}
}

// TestHTTPTimeouts: a server that accepts and never answers can't hold
// one of the app's requests forever, nor can a slow one past the client's
// own timeout (B5).
func TestHTTPTimeouts(t *testing.T) {
	stall := make(chan struct{})
	defer close(stall)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-stall:
		case <-r.Context().Done():
		}
	})}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	defer srv.Close()
	url := "http://" + l.Addr().String() + "/"

	saved := httpHeaderTimeout
	httpHeaderTimeout = 300 * time.Millisecond
	directOnce = sync.Once{}
	t.Cleanup(func() { httpHeaderTimeout = saved; directOnce = sync.Once{} })

	tc := NewTorController(t.TempDir())
	defer tc.Close()
	start := time.Now()
	if resp, err := tc.HTTPClient(PurposeUpdates, 0).Get(url); err == nil {
		resp.Body.Close()
		t.Fatal("a server that never answers was answered")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the header timeout took %v", d)
	}
	httpHeaderTimeout = time.Hour
	directOnce = sync.Once{}
	start = time.Now()
	if resp, err := tc.HTTPClient(PurposeAssistant, 200*time.Millisecond).Get(url); err == nil {
		resp.Body.Close()
		t.Fatal("the client's timeout didn't apply")
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("the client timeout took %v", d)
	}
}

// TestTorPurposesIsolated: each purpose goes by its own SOCKS
// credentials, hence its own Tor circuits (B5).
func TestTorPurposesIsolated(t *testing.T) {
	tc := NewTorController(t.TempDir())
	defer tc.Close()
	creds := map[string]string{}
	for _, p := range []string{PurposeUpdates, PurposeAssistant, PurposeRelayer("a.onion", "0xa"), PurposeRelayer("b.example", "0xa"), PurposeRelayer("b.example", "0xb")} {
		tr := tc.transport("127.0.0.1:9050", p)
		if tr != tc.transport("127.0.0.1:9050", p) {
			t.Fatalf("%s: a new transport for each request", p)
		}
		u, err := tr.Proxy(&http.Request{URL: &url.URL{Scheme: "https", Host: "x"}})
		if err != nil || u == nil || u.User == nil {
			t.Fatalf("%s: no SOCKS credentials", p)
		}
		pw, _ := u.User.Password()
		if other, dup := creds[pw]; dup {
			t.Fatalf("%s shares circuits with %s", p, other)
		}
		creds[pw] = p
		if tr.ResponseHeaderTimeout == 0 {
			t.Fatalf("%s: no header timeout", p)
		}
	}
}

// TestRelayHTTPClient: a relay service on this computer is reached
// directly, also while Tor is on and not there (L-h); an onion service
// isn't reached with Tor off, by a client made then or one made while Tor
// was on (L-g); any other goes by Tor's rules (fails closed).
func TestRelayHTTPClient(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	defer srv.Close()

	tc := NewTorController(t.TempDir())
	defer tc.Close()
	tc.Apply(GUIConfig{Tor: true, TorSystem: true, Proxy: closedPort(t)})
	deadline := time.Now().Add(5 * time.Second)
	for tc.Status().State == "starting" && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	const onion = "http://abcdefghijklmnopqrstuvwxyz234567abcdefghijklmnopqrstuv.onion"
	local := tc.RelayHTTPClient(srv.URL, "0xabc", 5*time.Second)
	resp, err := local.Get(srv.URL + "/v1/status/x")
	if err != nil {
		t.Fatalf("a relay service on this computer, Tor on: %v", err)
	}
	resp.Body.Close()
	if hits.Load() != 1 {
		t.Fatal("not reached")
	}
	// Any other service fails closed while Tor isn't there
	other := tc.RelayHTTPClient("https://relay.example", "0xabc", 5*time.Second)
	if resp, err := other.Get(srv.URL); err == nil {
		resp.Body.Close()
		t.Fatal("a request went out with Tor on and not there")
	}
	early := tc.RelayHTTPClient(onion, "0xabc", 5*time.Second)
	if early == nil {
		t.Fatal("no client for an onion service with Tor on")
	}

	tc.Apply(GUIConfig{})
	if tc.RelayHTTPClient(onion, "0xabc", time.Second) != nil || tc.RelayHTTPClient(onion+".", "0xabc", time.Second) != nil {
		t.Fatal("a client for an onion service with Tor off")
	}
	// Made while Tor was on, used once it's off: refused, not resolved
	if _, err := early.Get(onion + "/v1/status/x"); !errors.Is(err, errOnionWithoutTor) {
		t.Fatalf("an onion service with Tor turned off since: %v", err)
	}
	if _, err := early.Get("http://ABCDEFGHIJKLMNOPQRSTUVWXYZ234567ABCDEFGHIJKLMNOPQRSTUV.ONION./"); !errors.Is(err, errOnionWithoutTor) {
		t.Fatalf("an onion name in capitals, with a trailing dot: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatal("something reached the server")
	}
}

// TestLoopbackOnly (R26(c), R53): the loopback dialer connects only to
// loopback addresses: any other, which a "localhost" resolved elsewhere
// would give, is refused before the connection is made (errNotLoopback),
// so nothing reaches another computer, bypassing Tor.
func TestLoopbackOnly(t *testing.T) {
	for _, a := range []string{"127.0.0.1:80", "127.5.6.7:1", "[::1]:443"} {
		if err := loopbackOnly("tcp", a, nil); err != nil {
			t.Errorf("%s refused: %v", a, err)
		}
	}
	for _, a := range []string{"10.0.0.1:80", "192.0.2.1:443", "[2001:db8::1]:80", "0.0.0.0:80", "[::]:80"} {
		if err := loopbackOnly("tcp", a, nil); !errors.Is(err, errNotLoopback) {
			t.Errorf("%s: %v", a, err)
		}
	}
	if err := loopbackOnly("tcp", "localhost", nil); err == nil {
		t.Error("an address with no port taken")
	}

	// The transport's own dialer: a loopback service is reached, one
	// elsewhere isn't, its listener never sees a connection
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	dial := loopbackTransport().DialContext
	c, err := dial(context.Background(), "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("a loopback service: %v", err)
	}
	c.Close()
	var other net.IP
	if addrs, err := net.InterfaceAddrs(); err == nil {
		for _, a := range addrs {
			if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
				other = n.IP
				break
			}
		}
	}
	if other == nil {
		if _, err := dial(context.Background(), "tcp", "192.0.2.1:9"); !errors.Is(err, errNotLoopback) {
			t.Fatalf("an address elsewhere: %v", err)
		}
		return
	}
	far, err := net.Listen("tcp", net.JoinHostPort(other.String(), "0"))
	if err != nil {
		t.Skipf("no listener on %s: %v", other, err)
	}
	defer far.Close()
	accepted := make(chan struct{}, 1)
	go func() {
		if c, err := far.Accept(); err == nil {
			c.Close()
			accepted <- struct{}{}
		}
	}()
	if _, err := dial(context.Background(), "tcp", far.Addr().String()); !errors.Is(err, errNotLoopback) {
		t.Fatalf("an address of this computer's off loopback: %v", err)
	}
	select {
	case <-accepted:
		t.Fatal("the listener elsewhere saw a connection")
	case <-time.After(200 * time.Millisecond):
	}
}
