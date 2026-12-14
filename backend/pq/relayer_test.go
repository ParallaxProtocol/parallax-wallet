// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"context"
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
	} {
		if got, err := NormalizeRelayerURL(in); err != nil || got != want {
			t.Errorf("%q → %q, %v", in, got, err)
		}
	}
	for _, bad := range []string{"http://relay.example", "ftp://x", "https://user:pw@x", "https://x?a=1", "not a url", "https://"} {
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
