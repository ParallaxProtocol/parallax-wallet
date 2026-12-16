// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

import (
	"errors"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"
)

const (
	specAddr  = "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed"
	specInbox = "7e7e9c42a91bfef19fa929e5fda1b72e0ebc1a4c1141673e2794234d86addf4e"
	specID    = "4f3c2b1a0e9d8c7b6a5f4e3d2c1b0a99"
)

// The example of §4.4, as written there.
const specURI = "parallax:" + specAddr + "?amount=1.5&exp=1765843200&id=" + specID +
	"&memo=Dinner%20split&p=" + specInbox + "&r=wss%3A%2F%2Frelay.example.org"

func wei(s string) *big.Int {
	v, _ := new(big.Int).SetString(s, 10)
	return v
}

func TestParseSpecExample(t *testing.T) {
	u, err := Parse(specURI, MainnetChainID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Address.Hex() != specAddr || u.ChainID != MainnetChainID {
		t.Fatalf("address %s chain %d", u.Address.Hex(), u.ChainID)
	}
	if u.AmountWei.Cmp(wei("1500000000000000000")) != 0 || u.Exp != 1765843200 || u.ID != specID {
		t.Fatalf("amount %s exp %d id %s", u.AmountWei, u.Exp, u.ID)
	}
	if u.Memo != "Dinner split" || u.Inbox != specInbox || !reflect.DeepEqual(u.Relays, []string{"wss://relay.example.org"}) {
		t.Fatalf("memo %q inbox %s relays %v", u.Memo, u.Inbox, u.Relays)
	}
	if !u.IsRequest() {
		t.Fatal("not a request")
	}
	// Written back, it is the example itself: the example is canonical
	if got := u.String(); got != specURI {
		t.Fatalf("String\n got %s\nwant %s", got, specURI)
	}
}

func TestParse(t *testing.T) {
	req := "?amount=1&exp=1765843200&id=" + specID
	tests := []struct {
		name  string
		uri   string
		chain uint64
		err   error
	}{
		{"plain address", "parallax:" + specAddr, MainnetChainID, nil},
		{"lower case address", "parallax:" + strings.ToLower(specAddr), MainnetChainID, nil},
		{"upper case scheme", "PARALLAX:" + specAddr, MainnetChainID, nil},
		{"address with memo", "parallax:" + specAddr + "?memo=hi", MainnetChainID, nil},
		{"amount alone", "parallax:" + specAddr + "?amount=0.000000000000000001", MainnetChainID, nil},
		{"request without inbox", "parallax:" + specAddr + req, MainnetChainID, nil},
		{"chain given", "parallax:" + specAddr + "@2111" + req, 2111, nil},
		{"mainnet given", "parallax:" + specAddr + "@2110", MainnetChainID, nil},
		{"unknown key ignored", "parallax:" + specAddr + "?label=x&future_thing=1", MainnetChainID, nil},
		{"three relays", "parallax:" + specAddr + req + "&p=" + specInbox +
			"&r=wss%3A%2F%2Fa.org&r=wss%3A%2F%2Fb.org&r=ws%3A%2F%2Fabc.onion", MainnetChainID, nil},
		{"whole supply", "parallax:" + specAddr + "?amount=21000000", MainnetChainID, nil},

		{"other scheme", "ethereum:" + specAddr, MainnetChainID, ErrNotURI},
		{"no scheme", specAddr, MainnetChainID, ErrNotURI},
		{"bad checksum", "parallax:0x5AAeb6053F3E94C9b9A09f33669435E7Ef1BeAed", MainnetChainID, ErrChecksum},
		{"short address", "parallax:0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeA", MainnetChainID, ErrAddress},
		{"no 0x", "parallax:5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed00", MainnetChainID, ErrAddress},
		{"other chain", "parallax:" + specAddr + "@2111", MainnetChainID, ErrChain},
		{"mainnet link on testnet", "parallax:" + specAddr, 2111, ErrChain},
		{"chain with leading zero", "parallax:" + specAddr + "@02110", MainnetChainID, ErrChain},
		{"empty chain", "parallax:" + specAddr + "@", MainnetChainID, ErrChain},
		{"repeated key", "parallax:" + specAddr + "?memo=a&memo=b", MainnetChainID, ErrRepeated},
		{"repeated unknown key", "parallax:" + specAddr + "?x=a&x=b", MainnetChainID, ErrRepeated},
		{"four relays", "parallax:" + specAddr + req + "&p=" + specInbox +
			"&r=wss%3A%2F%2Fa.org&r=wss%3A%2F%2Fb.org&r=wss%3A%2F%2Fc.org&r=wss%3A%2F%2Fd.org", MainnetChainID, ErrRepeated},
		{"req- key", "parallax:" + specAddr + "?req-thing=1", MainnetChainID, ErrRequired},
		{"REQ- key", "parallax:" + specAddr + "?REQ-thing=1", MainnetChainID, ErrRequired},
		{"empty query", "parallax:" + specAddr + "?", MainnetChainID, ErrParam},
		{"param without =", "parallax:" + specAddr + "?memo", MainnetChainID, ErrParam},
		{"space in value", "parallax:" + specAddr + "?memo=a b", MainnetChainID, ErrParam},
		{"bad escape", "parallax:" + specAddr + "?memo=%zz", MainnetChainID, ErrParam},
		{"zero amount", "parallax:" + specAddr + "?amount=0", MainnetChainID, ErrAmount},
		{"negative amount", "parallax:" + specAddr + "?amount=-1", MainnetChainID, ErrAmount},
		{"over the supply", "parallax:" + specAddr + "?amount=21000000.000000000000000001", MainnetChainID, ErrAmount},
		{"19 decimals", "parallax:" + specAddr + "?amount=1.0000000000000000001", MainnetChainID, ErrAmount},
		{"exponent", "parallax:" + specAddr + "?amount=1e3", MainnetChainID, ErrAmount},
		{"trailing dot", "parallax:" + specAddr + "?amount=1.", MainnetChainID, ErrAmount},
		{"comma", "parallax:" + specAddr + "?amount=1,5", MainnetChainID, ErrAmount},
		{"bad exp", "parallax:" + specAddr + "?exp=soon", MainnetChainID, ErrExpiry},
		{"upper case id", "parallax:" + specAddr + "?amount=1&exp=1&id=" + strings.ToUpper(specID), MainnetChainID, ErrID},
		{"short id", "parallax:" + specAddr + "?amount=1&exp=1&id=abcd", MainnetChainID, ErrID},
		{"memo too long", "parallax:" + specAddr + "?memo=" + strings.Repeat("a", 281), MainnetChainID, ErrMemo},
		{"memo not UTF-8", "parallax:" + specAddr + "?memo=%FF", MainnetChainID, ErrMemo},
		{"upper case inbox", "parallax:" + specAddr + req + "&p=" + strings.ToUpper(specInbox), MainnetChainID, ErrInbox},
		{"plain ws relay", "parallax:" + specAddr + req + "&p=" + specInbox + "&r=ws%3A%2F%2Fa.org", MainnetChainID, ErrRelay},
		{"https relay", "parallax:" + specAddr + req + "&p=" + specInbox + "&r=https%3A%2F%2Fa.org", MainnetChainID, ErrRelay},
		{"id without amount", "parallax:" + specAddr + "?exp=1&id=" + specID, MainnetChainID, ErrIncomplete},
		{"id without exp", "parallax:" + specAddr + "?amount=1&id=" + specID, MainnetChainID, ErrIncomplete},
		{"inbox without id", "parallax:" + specAddr + "?p=" + specInbox, MainnetChainID, ErrIncomplete},
		{"relay without inbox", "parallax:" + specAddr + "?r=wss%3A%2F%2Fa.org", MainnetChainID, ErrIncomplete},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.uri, tt.chain)
			if !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want %v", err, tt.err)
			}
		})
	}
}

// A plain address is not a request, and its memo is kept as decoded.
func TestParsePlain(t *testing.T) {
	u, err := Parse("parallax:"+specAddr+"?memo=caf%C3%A9+bar", MainnetChainID)
	if err != nil {
		t.Fatal(err)
	}
	// "+" is a plus, not a space: BIP21 reads it so, and so does Parse
	if u.IsRequest() || u.AmountWei != nil || u.Memo != "café+bar" {
		t.Fatalf("%+v", u)
	}
}

func TestExpired(t *testing.T) {
	u := &URI{Exp: 1000}
	if u.Expired(time.Unix(999, 0)) || !u.Expired(time.Unix(1000, 0)) {
		t.Fatal("expiry boundary")
	}
	if (&URI{}).Expired(time.Unix(1<<40, 0)) {
		t.Fatal("no expiry expired")
	}
}

func TestAmount(t *testing.T) {
	for _, c := range []struct{ in, out string }{
		{"1", "1"},
		{"1.50", "1.5"},
		{"0.000000000000000001", "0.000000000000000001"},
		{"007.25", "7.25"},
		{"21000000", "21000000"},
	} {
		w, err := ParseAmount(c.in)
		if err != nil {
			t.Fatalf("%s: %v", c.in, err)
		}
		if got := FormatAmount(w); got != c.out {
			t.Fatalf("%s: formatted %s, want %s", c.in, got, c.out)
		}
	}
}

func TestStringOffMainnet(t *testing.T) {
	u, err := Parse("parallax:"+strings.ToLower(specAddr)+"@2111?memo=%E2%9C%93%20ok", 2111)
	if err != nil {
		t.Fatal(err)
	}
	want := "parallax:" + specAddr + "@2111?memo=%E2%9C%93%20ok"
	if got := u.String(); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestValidate(t *testing.T) {
	u, _ := Parse(specURI, MainnetChainID)
	if err := u.Validate(); err != nil {
		t.Fatal(err)
	}
	bad := *u
	bad.Exp = 0
	if !errors.Is(bad.Validate(), ErrIncomplete) {
		t.Fatal("request without expiry validated")
	}
	bad = *u
	bad.Memo = strings.Repeat("é", MaxMemo+1)
	if !errors.Is(bad.Validate(), ErrMemo) {
		t.Fatal("long memo validated")
	}
}

func TestSafeMemo(t *testing.T) {
	for _, c := range []struct{ in, out string }{
		{"Dinner split", "Dinner split"},
		{"  line\none\ttab ", "line one tab"},
		{"bell\x07 and nul\x00", "bell and nul"},
		{"‮evil‬ text", "evil text"},
		{"⁦iso⁩late", "isolate"},
		{"é", "é"}, // decomposed, composed by NFC
		{"del\u007f", "del"},
		{"c1\u0085x", "c1x"},
	} {
		if got := SafeMemo(c.in); got != c.out {
			t.Errorf("SafeMemo(%q) = %q, want %q", c.in, got, c.out)
		}
	}
}

// FuzzParse checks that whatever parses writes back to a URI that parses
// to the same thing (§14: build ∘ parse is the identity on valid input),
// and that the parser never panics.
func FuzzParse(f *testing.F) {
	f.Add(specURI)
	f.Add("parallax:" + specAddr)
	f.Add("parallax:" + specAddr + "@2111?memo=%E2%9C%93")
	f.Add("PARALLAX:" + strings.ToLower(specAddr) + "?amount=007.10&x=y")
	f.Fuzz(func(t *testing.T, s string) {
		for _, chain := range []uint64{MainnetChainID, 2111} {
			u, err := Parse(s, chain)
			if err != nil {
				continue
			}
			if err := u.Validate(); err != nil {
				t.Fatalf("%q parsed but doesn't validate: %v", s, err)
			}
			again, err := Parse(u.String(), chain)
			if err != nil {
				t.Fatalf("%q wrote %q, which doesn't parse: %v", s, u.String(), err)
			}
			if !reflect.DeepEqual(u, again) {
				t.Fatalf("%q: %+v became %+v", s, u, again)
			}
		}
	})
}
