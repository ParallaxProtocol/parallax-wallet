// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

func TestQuoteSignature(t *testing.T) {
	key, _ := crypto.GenerateKey()
	req := QuoteRequest{ChainID: 2110, Account: util.Address{0xac}, GasReserved: 2_000_000}
	q := &Quote{GasPrice: (*hexutil.Big)(big.NewInt(1e9)), RelayerFee: (*hexutil.Big)(big.NewInt(5e12)), ValidUntil: 1_800_000_000}
	if err := SignQuote(key, req, q); err != nil {
		t.Fatal(err)
	}
	if q.Relayer != crypto.PubkeyToAddress(key.PublicKey) {
		t.Fatal("quote not named by its signer")
	}
	if err := VerifyQuote(req, q); err != nil {
		t.Fatal(err)
	}
	// Each field is covered
	for name, mut := range map[string]func(*QuoteRequest, *Quote){
		"chain":      func(r *QuoteRequest, _ *Quote) { r.ChainID = 2111 },
		"account":    func(r *QuoteRequest, _ *Quote) { r.Account[0] ^= 1 },
		"gas":        func(r *QuoteRequest, _ *Quote) { r.GasReserved++ },
		"price":      func(_ *QuoteRequest, q *Quote) { q.GasPrice = (*hexutil.Big)(big.NewInt(2e9)) },
		"fee":        func(_ *QuoteRequest, q *Quote) { q.RelayerFee = (*hexutil.Big)(big.NewInt(6e12)) },
		"validUntil": func(_ *QuoteRequest, q *Quote) { q.ValidUntil++ },
		"relayer":    func(_ *QuoteRequest, q *Quote) { q.Relayer[3] ^= 1 },
		"no sig":     func(_ *QuoteRequest, q *Quote) { q.Signature = nil },
		"zero price": func(_ *QuoteRequest, q *Quote) { q.GasPrice = (*hexutil.Big)(big.NewInt(0)) },
		"nil fee":    func(_ *QuoteRequest, q *Quote) { q.RelayerFee = nil },
	} {
		r2, q2 := req, *q
		mut(&r2, &q2)
		if err := VerifyQuote(r2, &q2); !errors.Is(err, ErrQuoteSignature) {
			t.Errorf("%s changed: %v", name, err)
		}
	}
	// The hash is abi.encode of the six fields, as the spec says
	h, _ := QuoteHash(2110, util.Address{0xac}, 2_000_000, big.NewInt(1e9), big.NewInt(5e12), 1_800_000_000)
	enc, _ := quoteArgs.Pack(big.NewInt(2110), util.Address{0xac}, big.NewInt(2_000_000), big.NewInt(1e9), big.NewInt(5e12), big.NewInt(1_800_000_000))
	if len(enc) != 6*32 || crypto.Keccak256Hash(enc) != h {
		t.Fatal("quote hash isn't keccak256(abi.encode(...))")
	}
}

func TestNormalizeRelayerURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://relay.parallaxchain.org/": "https://relay.parallaxchain.org",
		" https://r.example:8443/base ":    "https://r.example:8443/base",
		"http://abcdefghijklmnop.onion":    "http://abcdefghijklmnop.onion",
		"http://127.0.0.1:9000":            "http://127.0.0.1:9000",
		// One service, however its host is written (R44)
		"https://Relay.Example/Base": "https://relay.example/Base",
		"HTTP://LOCALHOST:9000":      "http://localhost:9000",
		// ... and with or without its scheme's own port
		"https://relay.example:443":     "https://relay.example",
		"https://relay.example:0443/v1": "https://relay.example/v1",
		"https://relay.example:":        "https://relay.example",
		"http://127.0.0.1:80/":          "http://127.0.0.1",
		"http://[::1]:80":               "http://[::1]",
		"http://[::1]:8080":             "http://[::1]:8080",
		"https://relay.example:80":      "https://relay.example:80",
		"https://relay.example:08443":   "https://relay.example:8443",
	} {
		if got, err := NormalizeRelayerURL(in); err != nil || got != want {
			t.Errorf("%q → %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"http://relay.example", "ftp://x", "https://user:pw@x", "https://x?a=1", "https://x?", "https://x/p?", "not a url", "https://", "https://x:0", "https://x:65536"} {
		if _, err := NormalizeRelayerURL(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestRelayerClientBounds(t *testing.T) {
	key, _ := crypto.GenerateKey()
	mux := http.NewServeMux()
	var modeV atomic.Value
	modeV.Store("")
	mux.HandleFunc(PathQuote, func(w http.ResponseWriter, r *http.Request) {
		switch modeV.Load().(string) {
		case "huge":
			w.Write([]byte(`{"x":"` + strings.Repeat("a", MaxRelayerResponse) + `"}`))
		case "slow":
			time.Sleep(2 * time.Second)
		case "500":
			http.Error(w, "busy", http.StatusInternalServerError)
		case "badjson":
			w.Write([]byte("{"))
		case "otherkey":
			other, _ := crypto.GenerateKey()
			q := &Quote{GasPrice: (*hexutil.Big)(big.NewInt(1)), RelayerFee: (*hexutil.Big)(big.NewInt(0)), ValidUntil: 1}
			_ = SignQuote(other, QuoteRequest{ChainID: 2110}, q)
			q.Relayer = crypto.PubkeyToAddress(key.PublicKey)
			writeJSON(w, q)
		default:
			var req QuoteRequest
			readJSON(r, &req)
			q := &Quote{GasPrice: (*hexutil.Big)(big.NewInt(1e9)), RelayerFee: (*hexutil.Big)(big.NewInt(1)), ValidUntil: 9}
			_ = SignQuote(key, req, q)
			writeJSON(w, q)
		}
	})
	mux.HandleFunc(PathStatus, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"state":"exploded"}`))
	})
	mux.HandleFunc(PathSubmit, func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"txHash":"0x0000000000000000000000000000000000000000000000000000000000000000"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := &RelayerClient{BaseURL: srv.URL, HTTP: &http.Client{Timeout: 500 * time.Millisecond}}
	ctx := context.Background()
	req := QuoteRequest{ChainID: 2110, Account: util.Address{1}, GasReserved: 5}
	if q, err := c.Quote(ctx, req); err != nil || q.Relayer != crypto.PubkeyToAddress(key.PublicKey) {
		t.Fatalf("good quote: %v", err)
	}
	for _, m := range []string{"huge", "slow", "500", "badjson"} {
		modeV.Store(m)
		if _, err := c.Quote(ctx, req); !errors.Is(err, ErrRelayer) {
			t.Errorf("%s: %v", m, err)
		}
	}
	modeV.Store("otherkey")
	if _, err := c.Quote(ctx, req); !errors.Is(err, ErrQuoteSignature) {
		t.Errorf("quote signed by another key: %v", err)
	}
	if _, err := c.Status(ctx, util.Hash{1}); !errors.Is(err, ErrRelayer) {
		t.Errorf("unknown state: %v", err)
	}
	if _, err := c.Submit(ctx, SubmitRequest{}); !errors.Is(err, ErrRelayer) {
		t.Errorf("zero hash: %v", err)
	}
}

// TestRelayerClientRefusals: only a 4xx is a definite refusal; a 5xx or no
// answer may have reached the network. A redirect isn't followed, so a
// submit can't be led to a plaintext or local host; without an HTTP client
// nothing is reached directly.
func TestRelayerClientRefusals(t *testing.T) {
	var hit atomic.Int32
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit.Add(1) }))
	defer elsewhere.Close()
	var modeV atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch modeV.Load().(string) {
		case "400":
			http.Error(w, "no", http.StatusBadRequest)
		case "429":
			http.Error(w, "later", http.StatusTooManyRequests)
		case "502":
			http.Error(w, "gateway", http.StatusBadGateway)
		case "redirect":
			http.Redirect(w, r, elsewhere.URL+PathSubmit, http.StatusTemporaryRedirect)
		}
	}))
	defer srv.Close()
	c := &RelayerClient{BaseURL: srv.URL, HTTP: &http.Client{Timeout: time.Second}}
	ctx := context.Background()
	for mode, refused := range map[string]bool{"400": true, "429": true, "502": false, "redirect": false} {
		modeV.Store(mode)
		_, err := c.Submit(ctx, SubmitRequest{ChainID: 2110, Data: []byte{1}})
		if !errors.Is(err, ErrRelayer) || errors.Is(err, ErrRelayerRefused) != refused {
			t.Errorf("%s: %v, refused %v", mode, err, refused)
		}
	}
	if hit.Load() != 0 {
		t.Fatal("a redirect was followed")
	}
	if _, err := (&RelayerClient{BaseURL: srv.URL}).Submit(ctx, SubmitRequest{}); !errors.Is(err, ErrNoRelayerHTTP) {
		t.Fatalf("no HTTP client: %v", err)
	}
}

// TestWorkedQuote: the spec's worked quote (§13.5) is what the wallet and
// the reference relayer make of it, byte for byte: the request and answer
// as JSON, the quote's hash and the hash signed, the signature (RFC 6979,
// so the same each time), and that the wallet takes it at a policy price
// of 1 gwei (L44).
func TestWorkedQuote(t *testing.T) {
	key, err := crypto.HexToECDSA("4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318")
	if err != nil {
		t.Fatal(err)
	}
	if got := crypto.PubkeyToAddress(key.PublicKey); got != util.HexToAddress("0x2c7536e3605d9c16a7a3d7b1898e529396a65c23") {
		t.Fatalf("relayer address %s", got.Hex())
	}
	account := util.HexToAddress("0x1111111111111111111111111111111111111111")
	const g = 1_500_000
	price := big.NewInt(1_100_000_000)                                              // 1.1 gwei
	fee := new(big.Int).Div(new(big.Int).Mul(big.NewInt(g), price), big.NewInt(10)) // 10% of G × price
	if fee.Cmp(big.NewInt(165_000_000_000_000)) != 0 {
		t.Fatalf("fee %s, not 0.000165 LAX", fee)
	}
	validUntil := uint64(time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC).Unix())

	req := QuoteRequest{ChainID: 2110, Account: account, GasReserved: g}
	reqJSON, _ := json.Marshal(req)
	if want := `{"chainId":"0x83e","account":"0x1111111111111111111111111111111111111111","gasReserved":"0x16e360"}`; string(reqJSON) != want {
		t.Fatalf("request\n%s\nwant\n%s", reqJSON, want)
	}

	h, err := QuoteHash(2110, account, g, price, fee, validUntil)
	if err != nil {
		t.Fatal(err)
	}
	if got := util.Hash(h).Hex(); got != "0xaeb4799561d26fbba642fa1391cc70ae2c0dc687b05bd292ed616a0b31c59d98" {
		t.Fatalf("quoteHash %s", got)
	}
	if got := util.BytesToHash(personalHash(h)).Hex(); got != "0x750511533ec763b157096b4d18137ed8fec93a7bb838c81fc9c152647b70f071" {
		t.Fatalf("signed %s", got)
	}

	q := &Quote{GasPrice: (*hexutil.Big)(price), RelayerFee: (*hexutil.Big)(fee), ValidUntil: hexutil.Uint64(validUntil)}
	if err := SignQuote(key, req, q); err != nil {
		t.Fatal(err)
	}
	quoteJSON, _ := json.Marshal(q)
	want := `{"relayer":"0x2c7536e3605d9c16a7a3d7b1898e529396a65c23","gasPrice":"0x4190ab00",` +
		`"relayerFee":"0x96110e635000","validUntil":"0x6b1f3180",` +
		`"signature":"0x28295707594b2fb283175537173a2fd411f12d2ba5aaec9203e9d9061b7c908c592470cf65a7c1d7a17cf1db6811476ae00ef7650cef02ec465c739e7b800e941b"}`
	if string(quoteJSON) != want {
		t.Fatalf("quote\n%s\nwant\n%s", quoteJSON, want)
	}

	// The answer as the spec prints it decodes and checks
	var got Quote
	if err := json.Unmarshal([]byte(want), &got); err != nil {
		t.Fatal(err)
	}
	if err := VerifyQuote(req, &got); err != nil {
		t.Fatalf("the worked quote doesn't verify: %v", err)
	}
	// The wallet takes it at a policy price of 1 gwei: 1.1 gwei is within
	// 1.25 gwei, and the fee, about 10% of maxRefund (1.1 gwei × G), within
	// 25%
	policy := big.NewInt(1_000_000_000)
	maxGasPrice, ok := RelayerMaxGasPrice(got.GasPrice.ToInt(), policy)
	if !ok || maxGasPrice.Cmp(price) != 0 {
		t.Fatalf("RelayerMaxGasPrice = %v, %v", maxGasPrice, ok)
	}
	maxRefund := new(big.Int).Mul(maxGasPrice, big.NewInt(g))
	if !RelayerFeeAllowed(got.RelayerFee.ToInt(), maxRefund) {
		t.Fatal("the worked quote's fee is refused")
	}
	// A fee above 25% of it isn't
	if RelayerFeeAllowed(new(big.Int).Add(new(big.Int).Div(maxRefund, big.NewInt(4)), big.NewInt(1)), maxRefund) {
		t.Fatal("a fee above 25% of maxRefund is taken")
	}
}
