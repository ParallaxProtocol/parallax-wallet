// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

// Package payreq is the payment requests of docs/payment-requests-spec.md:
// the parallax: URI that describes one request, and the Nostr messages
// that carry it between wallets. It has no dependency on the wallet, so
// another program can read and write the same requests.
package payreq

import (
	"errors"
	"fmt"
	"math/big"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/ParallaxProtocol/parallax/v2/util"
)

// MainnetChainID is the chain a URI without "@chain" is for (§4.3).
const MainnetChainID = 2110

const (
	// Scheme is the URI's scheme, read in any case.
	Scheme = "parallax"
	// MaxMemo is the longest memo, in code points once decoded (§4.2).
	MaxMemo = 280
	// MaxRelays is how many relays a URI may name (§4.2).
	MaxRelays = 3
)

// MaxAmountWei is the most a request may ask for: the whole supply,
// 21,000,000 LAX (§4.2, §7.2).
var MaxAmountWei = new(big.Int).Mul(big.NewInt(21_000_000), big.NewInt(1e18))

// Why a URI is refused (§4.3): each its own, so the wallet can say which.
var (
	ErrNotURI     = errors.New("payreq: not a parallax: payment link")
	ErrAddress    = errors.New("payreq: the link's address isn't valid")
	ErrChecksum   = errors.New("payreq: the link's address fails its checksum")
	ErrChain      = errors.New("payreq: the link is for another network")
	ErrRepeated   = errors.New("payreq: the link repeats a parameter")
	ErrRequired   = errors.New("payreq: the link needs a parameter this wallet doesn't understand")
	ErrParam      = errors.New("payreq: the link has a malformed parameter")
	ErrAmount     = errors.New("payreq: the link's amount isn't valid")
	ErrExpiry     = errors.New("payreq: the link's expiry isn't valid")
	ErrID         = errors.New("payreq: the link's request id isn't valid")
	ErrMemo       = errors.New("payreq: the link's memo is too long or isn't text")
	ErrInbox      = errors.New("payreq: the link's inbox key isn't valid")
	ErrRelay      = errors.New("payreq: the link's relay isn't valid")
	ErrIncomplete = errors.New("payreq: the link is missing a parameter its request needs")
)

// URI is one parsed parallax: URI. Every field but Address is optional:
// a URI with only an address is a plain address, as the Receive page's QR
// code has always shown.
type URI struct {
	Address util.Address
	// ChainID is the chain it is for: the "@chain" given, else mainnet's.
	ChainID uint64
	// AmountWei is the amount asked, nil when none is.
	AmountWei *big.Int
	// Exp is when the request expires, in Unix seconds; 0 when none.
	Exp uint64
	// ID is the request's id, 32 lowercase hex digits; "" when none.
	ID string
	// Memo is as decoded, not yet made safe to show (SafeMemo does that).
	Memo string
	// Inbox is the requester's inbox key, x-only, 64 lowercase hex; "" when none.
	Inbox string
	// Relays are where the requester's inbox can be reached, at most three.
	Relays []string
}

var (
	reChain  = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)
	reKey    = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	reValue  = regexp.MustCompile(`^(?:[A-Za-z0-9._~!$'()*+,;:@/?-]|%[0-9A-Fa-f]{2})*$`)
	reAmount = regexp.MustCompile(`^[0-9]+(\.[0-9]{1,18})?$`)
	reExp    = regexp.MustCompile(`^[0-9]{1,19}$`)
	reID     = regexp.MustCompile(`^[0-9a-f]{32}$`)
	reInbox  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Parse reads a parallax: URI for the chain the wallet is on (§4.1–4.3).
// It doesn't look at the clock: whether the request has expired is
// Expired's to say, so an expired one can still be shown as such.
func Parse(s string, chain uint64) (*URI, error) {
	s = strings.TrimSpace(s)
	colon := strings.IndexByte(s, ':')
	if colon < 0 || !strings.EqualFold(s[:colon], Scheme) {
		return nil, ErrNotURI
	}
	rest := s[colon+1:]
	query := ""
	hasQuery := false
	if q := strings.IndexByte(rest, '?'); q >= 0 {
		rest, query, hasQuery = rest[:q], rest[q+1:], true
	}
	addrPart := rest
	u := &URI{ChainID: MainnetChainID}
	if at := strings.IndexByte(rest, '@'); at >= 0 {
		addrPart = rest[:at]
		c := rest[at+1:]
		if !reChain.MatchString(c) {
			return nil, ErrChain
		}
		id, err := strconv.ParseUint(c, 10, 64)
		if err != nil {
			return nil, ErrChain
		}
		u.ChainID = id
	}
	addr, err := parseAddress(addrPart)
	if err != nil {
		return nil, err
	}
	u.Address = addr
	if u.ChainID != chain {
		return nil, ErrChain
	}
	if hasQuery {
		if err := u.parseParams(query); err != nil {
			return nil, err
		}
	}
	return u, nil
}

// parseAddress reads the URI's address: "0x" and 40 hex digits, whose
// EIP-55 checksum must hold if it is in mixed case. Never the zero address.
func parseAddress(s string) (util.Address, error) {
	if len(s) != 42 || (s[:2] != "0x" && s[:2] != "0X") || !util.IsHexAddress(s) {
		return util.Address{}, ErrAddress
	}
	body := s[2:]
	if body != strings.ToLower(body) && body != strings.ToUpper(body) {
		if util.HexToAddress(s).Hex()[2:] != body {
			return util.Address{}, ErrChecksum
		}
	}
	addr := util.HexToAddress(s)
	if addr == (util.Address{}) {
		// Anything paid to it is burnt
		return util.Address{}, ErrAddress
	}
	return addr, nil
}

func (u *URI) parseParams(query string) error {
	seen := map[string]bool{}
	var amount, exp *string
	for _, p := range strings.Split(query, "&") {
		eq := strings.IndexByte(p, '=')
		if eq < 0 {
			return ErrParam
		}
		key, raw := p[:eq], p[eq+1:]
		if !reKey.MatchString(key) || !reValue.MatchString(raw) {
			return ErrParam
		}
		if strings.HasPrefix(strings.ToLower(key), "req-") {
			return ErrRequired
		}
		if key != "r" && seen[key] {
			return ErrRepeated
		}
		seen[key] = true
		value, err := url.PathUnescape(raw)
		if err != nil {
			return ErrParam
		}
		switch key {
		case "amount":
			amount = &value
		case "exp":
			exp = &value
		case "id":
			if !reID.MatchString(value) {
				return ErrID
			}
			u.ID = value
		case "memo":
			if !utf8.ValidString(value) || utf8.RuneCountInString(value) > MaxMemo {
				return ErrMemo
			}
			u.Memo = value
		case "p":
			if !reInbox.MatchString(value) {
				return ErrInbox
			}
			u.Inbox = value
		case "r":
			if len(u.Relays) == MaxRelays {
				return ErrRepeated
			}
			if !ValidRelay(value) {
				return ErrRelay
			}
			u.Relays = append(u.Relays, value)
		}
		// Any other key is ignored: a later version's, which this one
		// may go without (§4.3)
	}
	if amount != nil {
		wei, err := ParseAmount(*amount)
		if err != nil {
			return err
		}
		u.AmountWei = wei
	}
	if exp != nil {
		if !reExp.MatchString(*exp) {
			return ErrExpiry
		}
		e, err := strconv.ParseUint(*exp, 10, 64)
		if err != nil || e == 0 {
			return ErrExpiry
		}
		u.Exp = e
	}
	// What each needs alongside it (§4.2 "Required")
	if u.Inbox != "" && u.ID == "" ||
		u.ID != "" && (u.AmountWei == nil || u.Exp == 0) ||
		len(u.Relays) > 0 && u.Inbox == "" {
		return ErrIncomplete
	}
	return nil
}

// ValidRelay is whether s is a relay a URI may name: wss://, or ws:// for
// a .onion host, which Tor already encrypts end to end.
func ValidRelay(s string) bool {
	r, err := url.Parse(s)
	if err != nil || r.Host == "" || r.User != nil || r.Opaque != "" || r.Fragment != "" {
		return false
	}
	switch r.Scheme {
	case "wss":
		return true
	case "ws":
		return strings.HasSuffix(strings.ToLower(r.Hostname()), ".onion")
	}
	return false
}

// ParseAmount reads an amount of LAX in decimal coin units, as a URI
// gives it (BIP21's convention, not EIP-681's wei): more than 0, at most
// the whole supply, at most 18 decimals.
func ParseAmount(s string) (*big.Int, error) {
	if !reAmount.MatchString(s) {
		return nil, ErrAmount
	}
	whole, frac, _ := strings.Cut(s, ".")
	wei, ok := new(big.Int).SetString(whole+frac+strings.Repeat("0", 18-len(frac)), 10)
	if !ok || wei.Sign() <= 0 || wei.Cmp(MaxAmountWei) > 0 {
		return nil, ErrAmount
	}
	return wei, nil
}

// FormatAmount writes wei as LAX in decimal coin units, with no trailing
// zeros: the shortest form ParseAmount reads back to the same wei.
func FormatAmount(wei *big.Int) string {
	s := wei.String()
	if len(s) <= 18 {
		s = strings.Repeat("0", 19-len(s)) + s
	}
	whole, frac := s[:len(s)-18], strings.TrimRight(s[len(s)-18:], "0")
	if frac == "" {
		return whole
	}
	return whole + "." + frac
}

// Expired is whether the request's expiry has passed at now. A URI
// without one never expires.
func (u *URI) Expired(now time.Time) bool {
	return u.Exp != 0 && uint64(now.Unix()) >= u.Exp
}

// IsRequest is whether the URI asks for a payment that can be matched:
// it has an id, and so an amount and an expiry. Anything else is an
// address, with an amount or a memo perhaps.
func (u *URI) IsRequest() bool { return u.ID != "" }

// String writes the URI in its canonical form: the address checksummed,
// "@chain" only off mainnet, the parameters in a fixed order and
// everything but unreserved characters percent-encoded. Parse reads it
// back to the same URI.
func (u *URI) String() string {
	var b strings.Builder
	b.WriteString(Scheme + ":" + u.Address.Hex())
	if u.ChainID != MainnetChainID {
		b.WriteString("@" + strconv.FormatUint(u.ChainID, 10))
	}
	sep := "?"
	add := func(k, v string) {
		b.WriteString(sep + k + "=" + escape(v))
		sep = "&"
	}
	if u.AmountWei != nil {
		add("amount", FormatAmount(u.AmountWei))
	}
	if u.Exp != 0 {
		add("exp", strconv.FormatUint(u.Exp, 10))
	}
	if u.ID != "" {
		add("id", u.ID)
	}
	if u.Memo != "" {
		add("memo", u.Memo)
	}
	if u.Inbox != "" {
		add("p", u.Inbox)
	}
	for _, r := range u.Relays {
		add("r", r)
	}
	return b.String()
}

// Validate checks a URI about to be written as Parse would check it read:
// what String writes must parse.
func (u *URI) Validate() error {
	if u.Address == (util.Address{}) {
		return ErrAddress
	}
	if u.AmountWei != nil && (u.AmountWei.Sign() <= 0 || u.AmountWei.Cmp(MaxAmountWei) > 0) {
		return ErrAmount
	}
	if u.ID != "" && !reID.MatchString(u.ID) {
		return ErrID
	}
	if !utf8.ValidString(u.Memo) || utf8.RuneCountInString(u.Memo) > MaxMemo {
		return ErrMemo
	}
	if u.Inbox != "" && !reInbox.MatchString(u.Inbox) {
		return ErrInbox
	}
	if len(u.Relays) > MaxRelays {
		return ErrRelay
	}
	for _, r := range u.Relays {
		if !ValidRelay(r) {
			return ErrRelay
		}
	}
	if u.Inbox != "" && u.ID == "" ||
		u.ID != "" && (u.AmountWei == nil || u.Exp == 0) ||
		len(u.Relays) > 0 && u.Inbox == "" {
		return ErrIncomplete
	}
	return nil
}

// escape percent-encodes all but RFC 3986's unreserved characters.
func escape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
