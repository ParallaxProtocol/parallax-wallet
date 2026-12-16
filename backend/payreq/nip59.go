// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

// NIP-59 gift wraps (spec §8.1) and NIP-13 proof-of-work (spec §11.1). A
// message is a rumor, unsigned so it can't be shown to anyone else as the
// sender's; a seal signed by the sender carries it encrypted to the
// recipient; a gift wrap signed by a one-time key carries the seal, so a
// relay sees neither who sent it nor when.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"math/bits"
	"strconv"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
)

// timestampJitter is how far into the past a seal's and a wrap's
// created_at may be moved: 2 days, as NIP-59 says.
const timestampJitter = 2 * 24 * 60 * 60

var (
	errNotGiftWrap   = errors.New("payreq: not a gift wrap")
	errNotSeal       = errors.New("payreq: gift wrap doesn't hold a seal")
	errSealSender    = errors.New("payreq: seal and rumor are from different keys")
	errRumorSender   = errors.New("payreq: rumor isn't the sealing key's")
	errBadPoW        = errors.New("payreq: not enough proof-of-work")
	errPoWCommitment = errors.New("payreq: proof-of-work commits to too low a target")
	errBadTarget     = errors.New("payreq: proof-of-work target must be 0 to 256 bits")
)

// WrapOptions lets tests fix what wrapping draws at random. Nil, or a nil
// field, means crypto/rand and the clock.
type WrapOptions struct {
	Rand io.Reader
	Now  func() time.Time
}

func (o *WrapOptions) rand() io.Reader {
	if o == nil || o.Rand == nil {
		return rand.Reader
	}
	return o.Rand
}

func (o *WrapOptions) now() time.Time {
	if o == nil || o.Now == nil {
		return time.Now()
	}
	return o.Now()
}

// pastTimestamp gives now moved back by a random 0 to 2 days.
func (o *WrapOptions) pastTimestamp() (int64, error) {
	d, err := rand.Int(o.rand(), big.NewInt(timestampJitter))
	if err != nil {
		return 0, fmt.Errorf("payreq: randomness: %w", err)
	}
	return o.now().Unix() - d.Int64(), nil
}

// NewRumor makes a message's rumor (spec §7.1): an unsigned event of kind
// KindRumor from pubkey, with its id set. Its created_at is the real time;
// only the seal's and wrap's are moved.
func NewRumor(pubkey string, createdAt int64, tags [][]string, content string) Event {
	if tags == nil {
		tags = [][]string{}
	}
	e := Event{PubKey: pubkey, CreatedAt: createdAt, Kind: KindRumor, Tags: tags, Content: content}
	e.ID = e.ComputeID()
	return e
}

// Seal encrypts rumor to recipient in a kind 13 event signed by sender.
// The rumor must be sender's, or the recipient would discard it (spec §7.3
// rule 1).
func Seal(rumor Event, sender *btcec.PrivateKey, recipient *btcec.PublicKey, opts *WrapOptions) (Event, error) {
	if rumor.PubKey != PublicKeyHex(sender) {
		return Event{}, errRumorSender
	}
	if !rumor.validUTF8() {
		return Event{}, errBadUTF8
	}
	rumor.Sig = "" // a rumor is never signed
	rumor.ID = rumor.ComputeID()
	plain, err := json.Marshal(rumor)
	if err != nil {
		return Event{}, err
	}
	content, err := Encrypt(ConversationKey(sender, recipient), string(plain), opts.rand())
	if err != nil {
		return Event{}, err
	}
	createdAt, err := opts.pastTimestamp()
	if err != nil {
		return Event{}, err
	}
	seal := Event{CreatedAt: createdAt, Kind: KindSeal, Tags: [][]string{}, Content: content}
	if err := seal.sign(sender, opts.rand()); err != nil {
		return Event{}, err
	}
	return seal, nil
}

// GiftWrap encrypts seal to recipient in a kind 1059 event signed by a
// fresh key, tagged with the recipient, an expiration (NIP-40; none when
// expiration is 0) and difficulty bits of proof-of-work.
func GiftWrap(ctx context.Context, seal Event, recipient *btcec.PublicKey, expiration int64, difficulty int, opts *WrapOptions) (Event, error) {
	if difficulty < 0 || difficulty > 256 {
		return Event{}, errBadTarget
	}
	key, err := GenerateKey(opts.rand())
	if err != nil {
		return Event{}, err
	}
	plain, err := json.Marshal(seal)
	if err != nil {
		return Event{}, err
	}
	content, err := Encrypt(ConversationKey(key, recipient), string(plain), opts.rand())
	if err != nil {
		return Event{}, err
	}
	createdAt, err := opts.pastTimestamp()
	if err != nil {
		return Event{}, err
	}
	tags := [][]string{{"p", xOnlyHex(recipient)}}
	if expiration != 0 {
		tags = append(tags, []string{"expiration", strconv.FormatInt(expiration, 10)})
	}
	wrap := Event{PubKey: PublicKeyHex(key), CreatedAt: createdAt, Kind: KindGiftWrap, Tags: tags, Content: content}
	if err := Mine(ctx, &wrap, difficulty); err != nil {
		return Event{}, err
	}
	if err := wrap.sign(key, opts.rand()); err != nil {
		return Event{}, err
	}
	return wrap, nil
}

// Wrap seals rumor from sender and gift-wraps it to recipient.
func Wrap(ctx context.Context, rumor Event, sender *btcec.PrivateKey, recipient *btcec.PublicKey, expiration int64, difficulty int, opts *WrapOptions) (Event, error) {
	seal, err := Seal(rumor, sender, recipient, opts)
	if err != nil {
		return Event{}, err
	}
	return GiftWrap(ctx, seal, recipient, expiration, difficulty, opts)
}

// Unwrap opens a gift wrap sent to key and gives its rumor and seal. It
// checks the wrap's and seal's signatures, that the seal and rumor are
// from the same key (spec §7.3 rule 1), and the rumor's id. Whose key that
// is, and whether it may send to this inbox, is the caller's to check.
// Proof-of-work is checked apart (CheckPoW), before a wrap is opened.
func Unwrap(wrap Event, key *btcec.PrivateKey) (rumor, seal Event, err error) {
	if wrap.Kind != KindGiftWrap {
		return Event{}, Event{}, errNotGiftWrap
	}
	if err := wrap.Verify(); err != nil {
		return Event{}, Event{}, err
	}
	wrapPub, _ := ParsePublicKey(wrap.PubKey) // Verify parsed it
	sealJSON, err := Decrypt(ConversationKey(key, wrapPub), wrap.Content)
	if err != nil {
		return Event{}, Event{}, err
	}
	if err := json.Unmarshal([]byte(sealJSON), &seal); err != nil {
		return Event{}, Event{}, fmt.Errorf("payreq: seal: %w", err)
	}
	if seal.Kind != KindSeal {
		return Event{}, Event{}, errNotSeal
	}
	if err := seal.Verify(); err != nil {
		return Event{}, Event{}, err
	}
	sealPub, _ := ParsePublicKey(seal.PubKey)
	rumorJSON, err := Decrypt(ConversationKey(key, sealPub), seal.Content)
	if err != nil {
		return Event{}, Event{}, err
	}
	if err := json.Unmarshal([]byte(rumorJSON), &rumor); err != nil {
		return Event{}, Event{}, fmt.Errorf("payreq: rumor: %w", err)
	}
	if rumor.PubKey != seal.PubKey {
		return Event{}, Event{}, errSealSender
	}
	if err := rumor.CheckID(); err != nil {
		return Event{}, Event{}, err
	}
	return rumor, seal, nil
}

// xOnlyHex gives pub as a Nostr pubkey.
func xOnlyHex(pub *btcec.PublicKey) string {
	return hex.EncodeToString(schnorr.SerializePubKey(pub))
}

// Difficulty counts the leading zero bits of a hex event id (NIP-13).
func Difficulty(id string) int {
	n := 0
	for i := 0; i < len(id); i++ {
		v, ok := hexValue(id[i])
		if !ok {
			return 0
		}
		if v != 0 {
			return n + bits.LeadingZeros8(v) - 4
		}
		n += 4
	}
	return n
}

func hexValue(c byte) (uint8, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	}
	return 0, false
}

// Mine sets e's ["nonce", n, target] tag, last among its tags, and counts
// n up until e's id has target leading zero bits, then sets e.ID. The
// pubkey, created_at and content must be final, and e is signed after.
// It gives up with ctx's error when ctx ends.
func Mine(ctx context.Context, e *Event, target int) error {
	if target < 0 || target > 256 {
		return errBadTarget
	}
	tags := make([][]string, 0, len(e.Tags)+1)
	for _, t := range e.Tags {
		if len(t) == 0 || t[0] != "nonce" {
			tags = append(tags, t)
		}
	}
	targetStr := strconv.Itoa(target)
	e.Tags = append(tags, []string{"nonce", "0", targetStr})

	// The nonce is the only part that changes: serialize once with an
	// empty nonce and splice each try into the gap.
	nonceTag := e.Tags[len(e.Tags)-1]
	nonceTag[1] = ""
	ser := e.Serialize()
	gap := gapIndex(ser, targetStr, e.Content)
	prefix, suffix := ser[:gap], ser[gap:]
	buf := make([]byte, 0, len(ser)+20)

	for n := uint64(0); ; n++ {
		if n&0xfff == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		buf = append(buf[:0], prefix...)
		buf = strconv.AppendUint(buf, n, 10)
		buf = append(buf, suffix...)
		if leadingZeroBits(buf) >= target {
			nonceTag[1] = strconv.FormatUint(n, 10)
			e.ID = e.ComputeID()
			return nil
		}
	}
}

// gapIndex finds where the nonce goes in a serialized event whose last
// tag is ["nonce","",target]: before the `","<target>"]],<content>]` that
// ends it.
func gapIndex(ser []byte, target, content string) int {
	return len(ser) - len(`","`+target+`"]],]`) - len(appendString(nil, content))
}

// leadingZeroBits hashes a serialized event and counts its id's leading
// zero bits.
func leadingZeroBits(ser []byte) int {
	h := sha256.Sum256(ser)
	n := 0
	for _, b := range h {
		if b != 0 {
			return n + bits.LeadingZeros8(b)
		}
		n += 8
	}
	return n
}

// CheckPoW checks that e's id, computed afresh, has at least min leading
// zero bits, and that its nonce tag commits to a target of at least min,
// so a wrap mined for a lower bar that happened to clear this one is
// still refused (NIP-13).
func CheckPoW(e *Event, min int) error {
	if min <= 0 {
		return nil
	}
	if Difficulty(e.ComputeID()) < min {
		return errBadPoW
	}
	for _, t := range e.Tags {
		if len(t) >= 3 && t[0] == "nonce" {
			committed, err := strconv.Atoi(t[2])
			if err != nil || committed < min {
				return errPoWCommitment
			}
			return nil
		}
	}
	return errPoWCommitment
}
