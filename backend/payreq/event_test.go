// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

import (
	"bytes"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
)

// TestSchnorrBIP340Vectors runs BIP-340's own test vectors
// (bip-0340/test-vectors.csv in bitcoin/bips) through signHash and
// verifyHash. Vectors 15 to 18 sign messages that aren't 32 bytes, which
// Nostr never does, and are skipped.
func TestSchnorrBIP340Vectors(t *testing.T) {
	f, err := os.Open("testdata/bip340.vectors.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, row := range rows[1:] {
		index, secHex, pubHex, auxHex, msgHex, sigHex, result := row[0], row[1], row[2], row[3], row[4], row[5], row[6]
		pubHex, sigHex = strings.ToLower(pubHex), strings.ToLower(sigHex)
		msg, _ := hex.DecodeString(msgHex)
		if len(msg) != 32 {
			continue
		}
		var hash [32]byte
		copy(hash[:], msg)
		ran++

		if secHex != "" {
			sec, _ := hex.DecodeString(secHex)
			key, err := ParsePrivateKey(sec)
			if err != nil {
				t.Fatalf("vector %s: %v", index, err)
			}
			if got := PublicKeyHex(key); got != pubHex {
				t.Errorf("vector %s: pubkey %s, want %s", index, got, pubHex)
			}
			var aux [32]byte
			auxB, _ := hex.DecodeString(auxHex)
			copy(aux[:], auxB)
			sig, err := signHash(key, hash, aux)
			if err != nil {
				t.Fatalf("vector %s: %v", index, err)
			}
			if sig != sigHex {
				t.Errorf("vector %s: sig %s, want %s", index, sig, sigHex)
			}
		}
		err := verifyHash(pubHex, sigHex, hash)
		if want := result == "TRUE"; (err == nil) != want {
			t.Errorf("vector %s: verify gave %v, want valid=%v (%s)", index, err, want, row[7])
		}
	}
	if ran != 15 {
		t.Fatalf("ran %d vectors, want 15", ran)
	}
}

func TestEventSerializeEscaping(t *testing.T) {
	e := Event{
		PubKey:    strings.Repeat("ab", 32),
		CreatedAt: 1700000000,
		Kind:      1,
		Tags:      [][]string{{"p", "x"}, {"t", "a\"b"}},
		Content:   "line\nquote\" back\\ cr\r tab\t bs\b ff\f ctl\x01 del\x7f <&> é 😀  ",
	}
	want := `[0,"` + strings.Repeat("ab", 32) + `",1700000000,1,[["p","x"],["t","a\"b"]],` +
		`"line\nquote\" back\\ cr\r tab\t bs\b ff\f ctl\u0001 del` + "\x7f" + ` <&> é 😀 ` + " " + `"]`
	if got := string(e.Serialize()); got != want {
		t.Fatalf("serialize:\n got %s\nwant %s", got, want)
	}

	// No tags serialize as [], not null, in the id and on the wire.
	e = Event{PubKey: "00", Kind: 1}
	if got := string(e.Serialize()); got != `[0,"00",0,1,[],""]` {
		t.Fatalf("empty tags: %s", got)
	}
	wire, err := json.Marshal(e)
	if err != nil || !bytes.Contains(wire, []byte(`"tags":[]`)) || bytes.Contains(wire, []byte(`"sig"`)) {
		t.Fatalf("wire form %s, %v", wire, err)
	}
}

// TestEventKnownSignatures checks ids and signatures made by other
// implementations: the seal and gift wrap in NIP-59's example.
func TestEventKnownSignatures(t *testing.T) {
	ex := loadNIP59Example(t)
	if err := ex.Rumor.CheckID(); err != nil {
		t.Errorf("rumor: %v", err)
	}
	for name, e := range map[string]Event{"seal": ex.Seal, "wrap": ex.Wrap} {
		if err := e.Verify(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		e.Content += " "
		if err := e.Verify(); !errors.Is(err, errBadID) {
			t.Errorf("%s changed: %v, want errBadID", name, err)
		}
	}
	// The author's key gives the example's pubkey.
	sec, _ := hex.DecodeString(ex.AuthorSec)
	key, _ := ParsePrivateKey(sec)
	if PublicKeyHex(key) != ex.Seal.PubKey {
		t.Errorf("author pubkey %s, want %s", PublicKeyHex(key), ex.Seal.PubKey)
	}
}

func TestEventSignVerify(t *testing.T) {
	key, err := GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	e := Event{CreatedAt: 1700000000, Kind: 1, Tags: [][]string{{"p", "q"}}, Content: "hi\n\"there\""}
	if err := e.Sign(key); err != nil {
		t.Fatal(err)
	}
	if e.PubKey != PublicKeyHex(key) || len(e.ID) != 64 || len(e.Sig) != 128 {
		t.Fatalf("signed event %+v", e)
	}
	if err := e.Verify(); err != nil {
		t.Fatal(err)
	}

	// It survives the wire.
	wire, _ := json.Marshal(e)
	var back Event
	if err := json.Unmarshal(wire, &back); err != nil {
		t.Fatal(err)
	}
	if err := back.Verify(); err != nil {
		t.Fatalf("after JSON: %v", err)
	}

	bad := e
	bad.Sig = strings.Repeat("0", 128)
	if err := bad.Verify(); !errors.Is(err, errBadSig) {
		t.Errorf("zero sig: %v", err)
	}
	bad = e
	bad.Sig = strings.ToUpper(e.Sig)
	if err := bad.Verify(); !errors.Is(err, errBadSig) {
		t.Errorf("uppercase sig: %v", err)
	}
	other, _ := GenerateKey(nil)
	bad = e
	bad.PubKey = PublicKeyHex(other)
	bad.ID = bad.ComputeID()
	if err := bad.Verify(); !errors.Is(err, errBadSig) {
		t.Errorf("other pubkey: %v", err)
	}

	e.Content = "\xff"
	if err := e.Sign(key); !errors.Is(err, errBadUTF8) {
		t.Errorf("invalid UTF-8: %v", err)
	}
}

func TestParseKeys(t *testing.T) {
	n, _ := hex.DecodeString("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141")
	nMinus1, _ := hex.DecodeString("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364140")
	for name, b := range map[string][]byte{"zero": make([]byte, 32), "n": n, "short": nMinus1[:31]} {
		if _, err := ParsePrivateKey(b); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := ParsePrivateKey(nMinus1); err != nil {
		t.Errorf("n-1: %v", err)
	}

	key, _ := GenerateKey(nil)
	pub := PublicKeyHex(key)
	if _, err := ParsePublicKey(pub); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{strings.ToUpper(pub), pub[:62], pub + "00", strings.Repeat("f", 64)} {
		if _, err := ParsePublicKey(s); err == nil {
			t.Errorf("accepted %q", s)
		}
	}
}
