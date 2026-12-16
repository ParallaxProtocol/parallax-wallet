// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/btcsuite/btcd/btcec/v2"
)

// nip59Example is NIP-59's worked example (its "An Example" section),
// with the keys it gives.
type nip59Example struct {
	AuthorSec    string `json:"author_sec"`
	RecipientSec string `json:"recipient_sec"`
	Rumor        Event  `json:"rumor"`
	Seal         Event  `json:"seal"`
	Wrap         Event  `json:"wrap"`
}

func loadNIP59Example(t *testing.T) *nip59Example {
	t.Helper()
	raw, err := os.ReadFile("testdata/nip59.example.json")
	if err != nil {
		t.Fatal(err)
	}
	var ex nip59Example
	if err := json.Unmarshal(raw, &ex); err != nil {
		t.Fatal(err)
	}
	return &ex
}

func TestUnwrapNIP59Example(t *testing.T) {
	ex := loadNIP59Example(t)
	sec, _ := hex.DecodeString(ex.RecipientSec)
	key, err := ParsePrivateKey(sec)
	if err != nil {
		t.Fatal(err)
	}
	rumor, seal, err := Unwrap(ex.Wrap, key)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rumor, ex.Rumor) {
		t.Errorf("rumor %+v, want %+v", rumor, ex.Rumor)
	}
	if !reflect.DeepEqual(seal, ex.Seal) {
		t.Errorf("seal %+v, want %+v", seal, ex.Seal)
	}
}

func testKeys(t *testing.T, n int) []*btcec.PrivateKey {
	t.Helper()
	keys := make([]*btcec.PrivateKey, n)
	for i := range keys {
		k, err := GenerateKey(nil)
		if err != nil {
			t.Fatal(err)
		}
		keys[i] = k
	}
	return keys
}

func TestWrapRoundTrip(t *testing.T) {
	keys := testKeys(t, 3)
	sender, recipient, stranger := keys[0], keys[1], keys[2]
	now := time.Unix(1_800_000_000, 0)
	opts := &WrapOptions{Now: func() time.Time { return now }}

	rumor := NewRumor(PublicKeyHex(sender), now.Unix(), nil, `{"v":1,"type":"request"}`)
	exp := now.Unix() + 86400 + timestampJitter
	wrap, err := Wrap(context.Background(), rumor, sender, recipient.PubKey(), exp, 8, opts)
	if err != nil {
		t.Fatal(err)
	}

	if wrap.Kind != KindGiftWrap || wrap.PubKey == PublicKeyHex(sender) {
		t.Fatalf("wrap kind %d from %s", wrap.Kind, wrap.PubKey)
	}
	if wrap.CreatedAt > now.Unix() || wrap.CreatedAt <= now.Unix()-timestampJitter {
		t.Errorf("wrap created_at %d outside the 2 days before %d", wrap.CreatedAt, now.Unix())
	}
	wantTags := [][]string{
		{"p", PublicKeyHex(recipient)},
		{"expiration", strconv.FormatInt(exp, 10)},
	}
	if len(wrap.Tags) != 3 || !reflect.DeepEqual(wrap.Tags[:2], wantTags) || wrap.Tags[2][0] != "nonce" || wrap.Tags[2][2] != "8" {
		t.Errorf("wrap tags %v", wrap.Tags)
	}
	if err := CheckPoW(&wrap, 8); err != nil {
		t.Errorf("pow: %v", err)
	}

	// Through JSON, as a relay hands it back.
	raw, _ := json.Marshal(wrap)
	var got Event
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	r, seal, err := Unwrap(got, recipient)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r, rumor) {
		t.Errorf("rumor %+v, want %+v", r, rumor)
	}
	if seal.PubKey != PublicKeyHex(sender) || seal.Kind != KindSeal || len(seal.Tags) != 0 {
		t.Errorf("seal %+v", seal)
	}
	if seal.CreatedAt > now.Unix() || seal.CreatedAt <= now.Unix()-timestampJitter {
		t.Errorf("seal created_at %d", seal.CreatedAt)
	}

	if _, _, err := Unwrap(got, stranger); err == nil {
		t.Error("a stranger opened the wrap")
	}
	if _, _, err := Unwrap(got, sender); err == nil {
		t.Error("the sender opened the wrap: it was to the recipient")
	}
}

func TestWrapRejects(t *testing.T) {
	keys := testKeys(t, 3)
	sender, recipient, other := keys[0], keys[1], keys[2]
	ctx := context.Background()
	rumor := NewRumor(PublicKeyHex(sender), 1_800_000_000, nil, "hello")

	// Seal won't seal someone else's rumor.
	if _, err := Seal(rumor, other, recipient.PubKey(), nil); !errors.Is(err, errRumorSender) {
		t.Errorf("sealed another key's rumor: %v", err)
	}

	// A seal changed after signing.
	seal, err := Seal(rumor, sender, recipient.PubKey(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tampered := seal
	tampered.CreatedAt++
	wrap, err := GiftWrap(ctx, tampered, recipient.PubKey(), 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Unwrap(wrap, recipient); !errors.Is(err, errBadID) {
		t.Errorf("tampered seal: %v", err)
	}
	tampered = seal
	tampered.Sig = seal.Sig[:126] + "00"
	if tampered.Sig == seal.Sig {
		tampered.Sig = seal.Sig[:126] + "01"
	}
	wrap, _ = GiftWrap(ctx, tampered, recipient.PubKey(), 0, 0, nil)
	if _, _, err := Unwrap(wrap, recipient); !errors.Is(err, errBadSig) {
		t.Errorf("forged seal signature: %v", err)
	}

	// A seal signed by one key around a rumor from another (spec §7.3
	// rule 1): made by hand, since Seal refuses to.
	plain, _ := json.Marshal(rumor)
	content, err := Encrypt(ConversationKey(other, recipient.PubKey()), string(plain), nil)
	if err != nil {
		t.Fatal(err)
	}
	forged := Event{CreatedAt: 1_800_000_000, Kind: KindSeal, Tags: [][]string{}, Content: content}
	if err := forged.Sign(other); err != nil {
		t.Fatal(err)
	}
	wrap, _ = GiftWrap(ctx, forged, recipient.PubKey(), 0, 0, nil)
	if _, _, err := Unwrap(wrap, recipient); !errors.Is(err, errSealSender) {
		t.Errorf("seal key isn't rumor key: %v", err)
	}

	// A rumor whose id doesn't match it.
	bad := rumor
	bad.Content = "changed"
	plain, _ = json.Marshal(bad)
	content, _ = Encrypt(ConversationKey(sender, recipient.PubKey()), string(plain), nil)
	forged = Event{CreatedAt: 1_800_000_000, Kind: KindSeal, Tags: [][]string{}, Content: content}
	_ = forged.Sign(sender)
	wrap, _ = GiftWrap(ctx, forged, recipient.PubKey(), 0, 0, nil)
	if _, _, err := Unwrap(wrap, recipient); !errors.Is(err, errBadID) {
		t.Errorf("rumor id mismatch: %v", err)
	}

	// A wrap changed after signing, and something that isn't a wrap.
	wrap, _ = GiftWrap(ctx, seal, recipient.PubKey(), 0, 0, nil)
	changed := wrap
	changed.Tags = append(changed.Tags, []string{"x"})
	if _, _, err := Unwrap(changed, recipient); !errors.Is(err, errBadID) {
		t.Errorf("tampered wrap: %v", err)
	}
	if _, _, err := Unwrap(seal, recipient); !errors.Is(err, errNotGiftWrap) {
		t.Errorf("seal as wrap: %v", err)
	}
	if _, _, err := Unwrap(wrap, recipient); err != nil {
		t.Errorf("the untouched wrap: %v", err)
	}
}

func TestPoWDifficulty(t *testing.T) {
	for id, want := range map[string]int{
		"000f" + "0000": 12,
		"8000":          0,
		"1fff":          3,
		"0100":          7,
		"00":            8,
		"0g":            0,
		"":              0,
	} {
		if got := Difficulty(id); got != want {
			t.Errorf("Difficulty(%q) = %d, want %d", id, got, want)
		}
	}
	zero := make([]byte, 32)
	if got := Difficulty(hex.EncodeToString(zero)); got != 256 {
		t.Errorf("all zero: %d", got)
	}
}

func TestPoWMine(t *testing.T) {
	key := testKeys(t, 1)[0]
	e := Event{
		PubKey: PublicKeyHex(key), CreatedAt: 1_800_000_000, Kind: KindGiftWrap,
		Tags:    [][]string{{"p", "a"}, {"nonce", "5", "1"}, {"expiration", "9"}},
		Content: "line\n\"quoted\"\\",
	}
	if err := Mine(context.Background(), &e, 12); err != nil {
		t.Fatal(err)
	}
	if e.ID != e.ComputeID() || Difficulty(e.ID) < 12 {
		t.Fatalf("mined id %s", e.ID)
	}
	want := [][]string{{"p", "a"}, {"expiration", "9"}}
	if len(e.Tags) != 3 || !reflect.DeepEqual(e.Tags[:2], want) || e.Tags[2][0] != "nonce" || e.Tags[2][2] != "12" {
		t.Fatalf("tags %v", e.Tags)
	}
	if err := CheckPoW(&e, 12); err != nil {
		t.Fatal(err)
	}
	if err := e.Sign(key); err != nil || e.Verify() != nil || CheckPoW(&e, 12) != nil {
		t.Fatalf("after signing: %v", err)
	}
	if err := CheckPoW(&e, 0); err != nil {
		t.Errorf("no requirement: %v", err)
	}

	// Below the required difficulty.
	if Difficulty(e.ID) < 40 {
		if err := CheckPoW(&e, 40); err == nil {
			t.Error("accepted below the required difficulty")
		}
	}
	// A nonce that no longer matches the id.
	changed := e
	changed.Tags = [][]string{{"p", "a"}, {"expiration", "9"}, {"nonce", "999999999", "12"}}
	if Difficulty(changed.ComputeID()) < 12 {
		if err := CheckPoW(&changed, 12); !errors.Is(err, errBadPoW) {
			t.Errorf("stale nonce: %v", err)
		}
	}
	// No nonce tag at all.
	bare := Event{PubKey: e.PubKey, Kind: 1, Content: "x"}
	for i := 0; Difficulty(bare.ComputeID()) < 1; i++ {
		bare.CreatedAt = int64(i)
	}
	if err := CheckPoW(&bare, 1); !errors.Is(err, errPoWCommitment) {
		t.Errorf("no nonce tag: %v", err)
	}
}

// TestPoWCommitment checks that a lucky id doesn't pass for work aimed at
// a lower target (NIP-13): mined for 4 bits, it reaches 8, and is still
// refused at 8.
func TestPoWCommitment(t *testing.T) {
	e := Event{PubKey: "00", Kind: KindGiftWrap, Content: "c"}
	for i := 0; ; i++ {
		e.CreatedAt = int64(i)
		if err := Mine(context.Background(), &e, 4); err != nil {
			t.Fatal(err)
		}
		if Difficulty(e.ID) >= 8 {
			break
		}
	}
	if err := CheckPoW(&e, 4); err != nil {
		t.Fatal(err)
	}
	if err := CheckPoW(&e, 8); !errors.Is(err, errPoWCommitment) {
		t.Errorf("committed to 4, required 8: %v", err)
	}
}

func TestPoWMineCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e := Event{PubKey: "00", Kind: 1, Content: "x"}
	if err := Mine(ctx, &e, 256); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	if err := Mine(context.Background(), &e, 257); !errors.Is(err, errBadTarget) {
		t.Errorf("target 257: %v", err)
	}
}
