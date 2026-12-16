// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

// The Nostr events payment requests travel in (spec §5, §8): NIP-01
// events with BIP-340 Schnorr signatures.

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"unicode/utf8"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// Event kinds (spec §6.3, §7.1, §8.1). 32110 and 7110 are placeholders
// until checked against the NIP kind registry (spec §15).
const (
	KindAnnouncement = 32110
	KindRumor        = 7110
	KindSeal         = 13
	KindGiftWrap     = 1059
)

var (
	errBadPubKey  = errors.New("payreq: invalid public key")
	errBadPrivKey = errors.New("payreq: invalid private key")
	errBadID      = errors.New("payreq: event id doesn't match its contents")
	errBadSig     = errors.New("payreq: invalid event signature")
	errBadUTF8    = errors.New("payreq: event text isn't valid UTF-8")
)

// Event is a Nostr event (NIP-01). A rumor (NIP-59) is an Event with no
// signature, which its JSON leaves out.
type Event struct {
	ID        string     `json:"id"`
	PubKey    string     `json:"pubkey"`
	CreatedAt int64      `json:"created_at"`
	Kind      int        `json:"kind"`
	Tags      [][]string `json:"tags"`
	Content   string     `json:"content"`
	Sig       string     `json:"sig,omitempty"`
}

// MarshalJSON writes the event with tags as [] rather than null, and
// without HTML escaping, as other Nostr clients do.
func (e Event) MarshalJSON() ([]byte, error) {
	type plain Event
	p := plain(e)
	if p.Tags == nil {
		p.Tags = [][]string{}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// Serialize gives the bytes the event's id hashes:
// [0,pubkey,created_at,kind,tags,content] with NIP-01's escaping, so two
// implementations agree on the id byte for byte.
func (e *Event) Serialize() []byte {
	buf := make([]byte, 0, 128+len(e.Content))
	buf = append(buf, `[0,`...)
	buf = appendString(buf, e.PubKey)
	buf = append(buf, ',')
	buf = strconv.AppendInt(buf, e.CreatedAt, 10)
	buf = append(buf, ',')
	buf = strconv.AppendInt(buf, int64(e.Kind), 10)
	buf = append(buf, `,[`...)
	for i, tag := range e.Tags {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = append(buf, '[')
		for j, s := range tag {
			if j > 0 {
				buf = append(buf, ',')
			}
			buf = appendString(buf, s)
		}
		buf = append(buf, ']')
	}
	buf = append(buf, `],`...)
	buf = appendString(buf, e.Content)
	buf = append(buf, ']')
	return buf
}

// appendString appends s as a JSON string. NIP-01 names the escapes for
// \n " \ \r \t \b \f and keeps every other character verbatim; the other
// control characters, which JSON can't carry raw, take \u00xx as
// JSON.stringify writes them.
func appendString(buf []byte, s string) []byte {
	const hexDigits = "0123456789abcdef"
	buf = append(buf, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch c {
		case '\n':
			buf = append(buf, '\\', 'n')
		case '"':
			buf = append(buf, '\\', '"')
		case '\\':
			buf = append(buf, '\\', '\\')
		case '\r':
			buf = append(buf, '\\', 'r')
		case '\t':
			buf = append(buf, '\\', 't')
		case '\b':
			buf = append(buf, '\\', 'b')
		case '\f':
			buf = append(buf, '\\', 'f')
		default:
			if c < 0x20 {
				buf = append(buf, '\\', 'u', '0', '0', hexDigits[c>>4], hexDigits[c&0xf])
			} else {
				buf = append(buf, c)
			}
		}
	}
	return append(buf, '"')
}

// Hash is the sha256 of the serialized event: the id, as bytes.
func (e *Event) Hash() [32]byte {
	return sha256.Sum256(e.Serialize())
}

// ComputeID gives the event's id as lowercase hex.
func (e *Event) ComputeID() string {
	h := e.Hash()
	return hex.EncodeToString(h[:])
}

// validUTF8 reports whether every string the id covers is UTF-8. JSON
// can't carry anything else, so an event that isn't would reach others
// changed and its id wouldn't match.
func (e *Event) validUTF8() bool {
	if !utf8.ValidString(e.Content) {
		return false
	}
	for _, tag := range e.Tags {
		for _, s := range tag {
			if !utf8.ValidString(s) {
				return false
			}
		}
	}
	return true
}

// Sign sets the event's pubkey to key's, then its id and BIP-340
// signature, with fresh auxiliary randomness as BIP-340 recommends.
func (e *Event) Sign(key *btcec.PrivateKey) error {
	return e.sign(key, rand.Reader)
}

func (e *Event) sign(key *btcec.PrivateKey, r io.Reader) error {
	if !e.validUTF8() {
		return errBadUTF8
	}
	e.PubKey = PublicKeyHex(key)
	h := e.Hash()
	var aux [32]byte
	if _, err := io.ReadFull(r, aux[:]); err != nil {
		return fmt.Errorf("payreq: randomness: %w", err)
	}
	sig, err := signHash(key, h, aux)
	if err != nil {
		return err
	}
	e.ID = hex.EncodeToString(h[:])
	e.Sig = sig
	return nil
}

// signHash gives key's BIP-340 signature over hash, as lowercase hex.
func signHash(key *btcec.PrivateKey, hash, aux [32]byte) (string, error) {
	sig, err := schnorr.Sign(key, hash[:], schnorr.CustomNonce(aux))
	if err != nil {
		return "", fmt.Errorf("payreq: sign: %w", err)
	}
	return hex.EncodeToString(sig.Serialize()), nil
}

// Verify checks that the id matches the event's contents and that the
// signature is the pubkey's over it.
func (e *Event) Verify() error {
	if err := e.CheckID(); err != nil {
		return err
	}
	return verifyHash(e.PubKey, e.Sig, e.Hash())
}

// verifyHash checks a hex BIP-340 signature by a Nostr pubkey over hash.
func verifyHash(pubkey, sig string, hash [32]byte) error {
	pub, err := ParsePublicKey(pubkey)
	if err != nil {
		return err
	}
	if len(sig) != 128 || !isLowerHex(sig) {
		return errBadSig
	}
	raw, _ := hex.DecodeString(sig)
	s, err := schnorr.ParseSignature(raw)
	if err != nil || !s.Verify(hash[:], pub) {
		return errBadSig
	}
	return nil
}

// CheckID checks the id alone: all a rumor, which has no signature, has.
func (e *Event) CheckID() error {
	if e.ID != e.ComputeID() {
		return errBadID
	}
	return nil
}

// GenerateKey makes a private key from r (crypto/rand when nil), drawing
// again in the rare case the bytes aren't a valid scalar.
func GenerateKey(r io.Reader) (*btcec.PrivateKey, error) {
	if r == nil {
		r = rand.Reader
	}
	var b [32]byte
	for {
		if _, err := io.ReadFull(r, b[:]); err != nil {
			return nil, fmt.Errorf("payreq: randomness: %w", err)
		}
		if key, err := ParsePrivateKey(b[:]); err == nil {
			return key, nil
		}
	}
}

// ParsePrivateKey reads a 32-byte private key, refusing 0 and anything
// not below the curve order rather than reducing it, as BIP-340 and
// NIP-44 require.
func ParsePrivateKey(b []byte) (*btcec.PrivateKey, error) {
	if len(b) != 32 {
		return nil, errBadPrivKey
	}
	var s btcec.ModNScalar
	if overflow := s.SetByteSlice(b); overflow || s.IsZero() {
		return nil, errBadPrivKey
	}
	key, _ := btcec.PrivKeyFromBytes(b)
	return key, nil
}

// PublicKeyHex gives key's BIP-340 x-only public key as 64 lowercase hex
// characters: a Nostr pubkey.
func PublicKeyHex(key *btcec.PrivateKey) string {
	return hex.EncodeToString(schnorr.SerializePubKey(key.PubKey()))
}

// ParsePublicKey reads a Nostr pubkey: 64 lowercase hex characters, the x
// coordinate of a point on the curve (its even-y point, per BIP-340).
func ParsePublicKey(s string) (*btcec.PublicKey, error) {
	if len(s) != 64 || !isLowerHex(s) {
		return nil, errBadPubKey
	}
	raw, _ := hex.DecodeString(s)
	pub, err := schnorr.ParsePubKey(raw)
	if err != nil {
		return nil, errBadPubKey
	}
	return pub, nil
}

// isLowerHex reports whether s is lowercase hex, as NIP-01 writes ids,
// keys and signatures.
func isLowerHex(s string) bool {
	if len(s)%2 != 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
