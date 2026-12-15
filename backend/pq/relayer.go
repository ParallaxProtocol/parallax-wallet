// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

// The relayer API, version 1 (PQ-ACCOUNT-SPEC.md §8.5): what the wallet
// asks of relay services and what the reference relayer serves.
//
//	POST /v1/quote          {chainId, account, gasReserved} → Quote
//	POST /v1/submit         {chainId, to, data}             → {txHash}
//	GET  /v1/status/{hash}                                  → Status
//
// A relayer is trusted with nothing: it can refuse or delay an intent and
// choose when to submit it, never change it or take more than it signed.

// Relayer API paths.
const (
	PathQuote  = "/v1/quote"
	PathSubmit = "/v1/submit"
	PathStatus = "/v1/status/"
)

// Bounds on the relayer API's messages: a response over MaxRelayerResponse
// is refused (implementation plan §5.1), a submit body over MaxSubmitBody
// too (above the node's 128 KB transaction limit, so any intent fits).
const (
	MaxRelayerResponse = 64 << 10
	MaxSubmitBody      = 192 << 10
	MaxQuoteBody       = 4 << 10
)

// Relay statuses.
const (
	RelayPending = "pending"
	RelayMined   = "mined"
	RelayDropped = "dropped"
)

// QuoteRequest asks a relayer for its price to submit an intent of an
// account reserving gasReserved gas.
type QuoteRequest struct {
	ChainID     hexutil.Uint64 `json:"chainId"`
	Account     util.Address   `json:"account"`
	GasReserved hexutil.Uint64 `json:"gasReserved"`
}

// Quote is a relayer's signed offer: it commits to submitting an intent
// that matches it until ValidUntil.
type Quote struct {
	Relayer    util.Address   `json:"relayer"`
	GasPrice   *hexutil.Big   `json:"gasPrice"`
	RelayerFee *hexutil.Big   `json:"relayerFee"`
	ValidUntil hexutil.Uint64 `json:"validUntil"` // unix seconds
	Signature  hexutil.Bytes  `json:"signature"`
}

// SubmitRequest hands a relayer a signed execute for an account.
type SubmitRequest struct {
	ChainID hexutil.Uint64 `json:"chainId"`
	To      util.Address   `json:"to"`
	Data    hexutil.Bytes  `json:"data"`
}

// SubmitResponse is the transaction the relayer sent.
type SubmitResponse struct {
	TxHash util.Hash `json:"txHash"`
}

// Status is what became of a submitted intent.
type Status struct {
	State       string          `json:"state"`
	BlockNumber *hexutil.Uint64 `json:"blockNumber,omitempty"`
	Success     *bool           `json:"success,omitempty"`
}

var quoteArgs = abi.Arguments{
	{Type: mustType("uint256")}, {Type: mustType("address")}, {Type: mustType("uint256")},
	{Type: mustType("uint256")}, {Type: mustType("uint256")}, {Type: mustType("uint256")},
}

// QuoteHash is what a relayer signs (spec §8.5, amendment 3):
// keccak256(abi.encode(chainId, account, gasReserved, gasPrice,
// relayerFee, validUntil)), signed as an EIP-191 personal message.
func QuoteHash(chainID uint64, account util.Address, gasReserved uint64, gasPrice, relayerFee *big.Int, validUntil uint64) ([32]byte, error) {
	enc, err := quoteArgs.Pack(new(big.Int).SetUint64(chainID), account, new(big.Int).SetUint64(gasReserved),
		gasPrice, relayerFee, new(big.Int).SetUint64(validUntil))
	if err != nil {
		return [32]byte{}, err
	}
	return crypto.Keccak256Hash(enc), nil
}

// personalHash is the EIP-191 personal-message hash of a 32-byte digest.
func personalHash(h [32]byte) []byte {
	return crypto.Keccak256([]byte("\x19Ethereum Signed Message:\n32"), h[:])
}

var ErrQuoteSignature = errors.New("pq: the relayer's quote isn't signed by it")

// SignQuote signs a quote for req with the relayer's key.
func SignQuote(key *ecdsa.PrivateKey, req QuoteRequest, q *Quote) error {
	h, err := QuoteHash(uint64(req.ChainID), req.Account, uint64(req.GasReserved), q.GasPrice.ToInt(), q.RelayerFee.ToInt(), uint64(q.ValidUntil))
	if err != nil {
		return err
	}
	sig, err := crypto.Sign(personalHash(h), key)
	if err != nil {
		return err
	}
	sig[64] += 27
	q.Relayer = crypto.PubkeyToAddress(key.PublicKey)
	q.Signature = sig
	return nil
}

// VerifyQuote checks a quote answers req and is signed by its relayer.
func VerifyQuote(req QuoteRequest, q *Quote) error {
	if q == nil || q.GasPrice == nil || q.RelayerFee == nil || q.GasPrice.ToInt().Sign() <= 0 || q.RelayerFee.ToInt().Sign() < 0 {
		return fmt.Errorf("%w: incomplete quote", ErrQuoteSignature)
	}
	if len(q.Signature) != 65 {
		return ErrQuoteSignature
	}
	h, err := QuoteHash(uint64(req.ChainID), req.Account, uint64(req.GasReserved), q.GasPrice.ToInt(), q.RelayerFee.ToInt(), uint64(q.ValidUntil))
	if err != nil {
		return err
	}
	sig := bytes.Clone(q.Signature)
	if sig[64] >= 27 {
		sig[64] -= 27
	}
	pub, err := crypto.SigToPub(personalHash(h), sig)
	if err != nil || crypto.PubkeyToAddress(*pub) != q.Relayer {
		return ErrQuoteSignature
	}
	return nil
}

// RelayerClient talks to one relay service. Its HTTP client should go
// through Tor when Tor is on, on circuits of its own (implementation plan
// §5.4).
type RelayerClient struct {
	BaseURL string
	HTTP    *http.Client
}

var ErrRelayer = errors.New("pq: the relay service didn't answer properly")

// ErrRelayerRefused is a relay service's definite no: it answered a request
// with a 4xx status, so it took nothing (spec §8.5 step 3). Every other
// failure (no answer, a timeout, a 5xx, an answer that doesn't decode) is
// not definite: a submit may have reached the network all the same.
var ErrRelayerRefused = errors.New("pq: the relay service refused")

// ErrNoRelayerHTTP: the client has no HTTP client to reach the service by.
// There's no fallback to a direct connection, which would bypass Tor.
var ErrNoRelayerHTTP = errors.New("pq: no way to reach the relay service")

// NormalizeRelayerURL checks a relay service's URL: https, or http for an
// onion service or this computer. Its host comes back in lower case, and
// its port without the scheme's own (443, 80) or leading zeros, so one
// service written twice in different cases, or with and without its
// default port, is one service.
func NormalizeRelayerURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", fmt.Errorf("pq: not a relay service URL: %q", raw)
	}
	host := strings.ToLower(u.Hostname())
	// A trailing dot is the same name, which the onion and local checks
	// below and the app's would miss
	if strings.HasSuffix(host, ".") {
		return "", fmt.Errorf("pq: not a relay service URL: %q", raw)
	}
	local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && (strings.HasSuffix(host, ".onion") || local):
	default:
		return "", fmt.Errorf("pq: a relay service must use https, or http over an onion service: %q", raw)
	}
	name := host
	if strings.Contains(name, ":") {
		name = "[" + name + "]"
	}
	if p := u.Port(); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil || n == 0 {
			return "", fmt.Errorf("pq: not a relay service URL: %q", raw)
		}
		if !(u.Scheme == "https" && n == 443 || u.Scheme == "http" && n == 80) {
			name += ":" + strconv.FormatUint(n, 10)
		}
	}
	u.Host = name
	return strings.TrimRight(u.String(), "/"), nil
}

func (c *RelayerClient) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.HTTP == nil {
		return ErrNoRelayerHTTP
	}
	// A redirect isn't followed: it could lead a submit (307/308 replay the
	// body) to a plaintext host or into the local network, past the
	// https-or-onion rule the service's URL was checked against
	hc := *c.HTTP
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRelayer, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxRelayerResponse+1))
	if err != nil {
		return fmt.Errorf("%w: %v", ErrRelayer, err)
	}
	if len(data) > MaxRelayerResponse {
		return fmt.Errorf("%w: its answer is too long", ErrRelayer)
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(data))
		if len(msg) > 200 {
			msg = msg[:200]
		}
		if resp.StatusCode >= 400 && resp.StatusCode < 500 {
			return fmt.Errorf("%w: %w: %s: %s", ErrRelayer, ErrRelayerRefused, resp.Status, msg)
		}
		return fmt.Errorf("%w: %s: %s", ErrRelayer, resp.Status, msg)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(out); err != nil {
		return fmt.Errorf("%w: %v", ErrRelayer, err)
	}
	return nil
}

// Quote asks for the relayer's price and checks its signature.
func (c *RelayerClient) Quote(ctx context.Context, req QuoteRequest) (*Quote, error) {
	var q Quote
	if err := c.do(ctx, http.MethodPost, PathQuote, req, &q); err != nil {
		return nil, err
	}
	if err := VerifyQuote(req, &q); err != nil {
		return nil, err
	}
	return &q, nil
}

// Submit hands the relayer a signed execute.
func (c *RelayerClient) Submit(ctx context.Context, req SubmitRequest) (util.Hash, error) {
	var r SubmitResponse
	if err := c.do(ctx, http.MethodPost, PathSubmit, req, &r); err != nil {
		return util.Hash{}, err
	}
	if r.TxHash == (util.Hash{}) {
		return util.Hash{}, fmt.Errorf("%w: no transaction hash", ErrRelayer)
	}
	return r.TxHash, nil
}

// Status asks what became of a submitted intent.
func (c *RelayerClient) Status(ctx context.Context, hash util.Hash) (*Status, error) {
	var s Status
	if err := c.do(ctx, http.MethodGet, PathStatus+hash.Hex(), nil, &s); err != nil {
		return nil, err
	}
	switch s.State {
	case RelayPending, RelayMined, RelayDropped:
		return &s, nil
	}
	return nil, fmt.Errorf("%w: unknown state %q", ErrRelayer, s.State)
}

// writeJSON and readJSON serve the relayer API's messages, for relayers
// and tests.
func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(io.LimitReader(r.Body, MaxSubmitBody))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}
