// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The official NIP-44 test vectors, nip44.vectors.json from
// github.com/paulmillr/nip44, whose sha256 NIP-44 publishes:
// 269ed0f69e4c192512cc779e78c555090cebc7c785b609e338a62afc3ce25040.
const nip44VectorsSHA256 = "269ed0f69e4c192512cc779e78c555090cebc7c785b609e338a62afc3ce25040"

type nip44Vectors struct {
	V2 struct {
		Valid struct {
			GetConversationKey []struct {
				Sec1, Pub2      string
				ConversationKey string `json:"conversation_key"`
			} `json:"get_conversation_key"`
			GetMessageKeys struct {
				ConversationKey string `json:"conversation_key"`
				Keys            []struct {
					Nonce       string `json:"nonce"`
					ChachaKey   string `json:"chacha_key"`
					ChachaNonce string `json:"chacha_nonce"`
					HmacKey     string `json:"hmac_key"`
				} `json:"keys"`
			} `json:"get_message_keys"`
			CalcPaddedLen  [][2]int `json:"calc_padded_len"`
			EncryptDecrypt []struct {
				Sec1, Sec2, Nonce, Plaintext, Payload string
				ConversationKey                       string `json:"conversation_key"`
			} `json:"encrypt_decrypt"`
			EncryptDecryptLongMsg []struct {
				ConversationKey string `json:"conversation_key"`
				Nonce, Pattern  string
				Repeat          int
				PlaintextSHA256 string `json:"plaintext_sha256"`
				PayloadSHA256   string `json:"payload_sha256"`
			} `json:"encrypt_decrypt_long_msg"`
		} `json:"valid"`
		Invalid struct {
			EncryptMsgLengths  []int `json:"encrypt_msg_lengths"`
			GetConversationKey []struct {
				Sec1, Pub2, Note string
			} `json:"get_conversation_key"`
			Decrypt []struct {
				ConversationKey string `json:"conversation_key"`
				Payload, Note   string
			} `json:"decrypt"`
		} `json:"invalid"`
	} `json:"v2"`
}

func loadNIP44Vectors(t *testing.T) *nip44Vectors {
	t.Helper()
	raw, err := os.ReadFile("testdata/nip44.vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(raw); hex.EncodeToString(sum[:]) != nip44VectorsSHA256 {
		t.Fatalf("nip44.vectors.json sha256 %x, want %s", sum, nip44VectorsSHA256)
	}
	var v nip44Vectors
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustKey32(t *testing.T, s string) [32]byte {
	t.Helper()
	var k [32]byte
	if copy(k[:], mustHex(t, s)) != 32 {
		t.Fatalf("%s isn't 32 bytes", s)
	}
	return k
}

func TestNIP44ConversationKey(t *testing.T) {
	v := loadNIP44Vectors(t)
	for i, c := range v.V2.Valid.GetConversationKey {
		key, err := ParsePrivateKey(mustHex(t, c.Sec1))
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		pub, err := ParsePublicKey(c.Pub2)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		ck := ConversationKey(key, pub)
		if got := hex.EncodeToString(ck[:]); got != c.ConversationKey {
			t.Errorf("%d: %s, want %s", i, got, c.ConversationKey)
		}
	}
	if len(v.V2.Valid.GetConversationKey) == 0 {
		t.Fatal("no vectors")
	}

	for _, c := range v.V2.Invalid.GetConversationKey {
		_, errKey := ParsePrivateKey(mustHex(t, c.Sec1))
		_, errPub := ParsePublicKey(c.Pub2)
		if errKey == nil && errPub == nil {
			t.Errorf("%s: accepted", c.Note)
		}
	}
}

func TestNIP44MessageKeys(t *testing.T) {
	v := loadNIP44Vectors(t)
	mk := v.V2.Valid.GetMessageKeys
	ck := mustKey32(t, mk.ConversationKey)
	for i, c := range mk.Keys {
		key, nonce, hmacKey := messageKeys(ck, mustHex(t, c.Nonce))
		if hex.EncodeToString(key) != c.ChachaKey || hex.EncodeToString(nonce) != c.ChachaNonce || hex.EncodeToString(hmacKey) != c.HmacKey {
			t.Errorf("%d: got %x %x %x", i, key, nonce, hmacKey)
		}
	}
	if len(mk.Keys) == 0 {
		t.Fatal("no vectors")
	}
}

func TestNIP44CalcPaddedLen(t *testing.T) {
	v := loadNIP44Vectors(t)
	for _, c := range v.V2.Valid.CalcPaddedLen {
		if got := calcPaddedLen(c[0]); got != c[1] {
			t.Errorf("calcPaddedLen(%d) = %d, want %d", c[0], got, c[1])
		}
	}
}

func TestNIP44EncryptDecrypt(t *testing.T) {
	v := loadNIP44Vectors(t)
	for i, c := range v.V2.Valid.EncryptDecrypt {
		key1, err1 := ParsePrivateKey(mustHex(t, c.Sec1))
		key2, err2 := ParsePrivateKey(mustHex(t, c.Sec2))
		if err1 != nil || err2 != nil {
			t.Fatalf("%d: %v %v", i, err1, err2)
		}
		// Each side reaches the same conversation key.
		ck := ConversationKey(key1, key2.PubKey())
		if hex.EncodeToString(ck[:]) != c.ConversationKey {
			t.Fatalf("%d: conversation key %x", i, ck)
		}
		if ConversationKey(key2, key1.PubKey()) != ck {
			t.Fatalf("%d: conversation key isn't symmetric", i)
		}
		payload, err := encryptNonce(ck, c.Plaintext, mustHex(t, c.Nonce))
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if payload != c.Payload {
			t.Errorf("%d: payload %s, want %s", i, payload, c.Payload)
		}
		plain, err := Decrypt(ck, c.Payload)
		if err != nil || plain != c.Plaintext {
			t.Errorf("%d: decrypt %q, %v", i, plain, err)
		}
	}
	if len(v.V2.Valid.EncryptDecrypt) == 0 {
		t.Fatal("no vectors")
	}
}

func TestNIP44LongMessages(t *testing.T) {
	v := loadNIP44Vectors(t)
	for i, c := range v.V2.Valid.EncryptDecryptLongMsg {
		plain := strings.Repeat(c.Pattern, c.Repeat)
		if sum := sha256.Sum256([]byte(plain)); hex.EncodeToString(sum[:]) != c.PlaintextSHA256 {
			t.Fatalf("%d: plaintext sha256 %x", i, sum)
		}
		ck := mustKey32(t, c.ConversationKey)
		payload, err := encryptNonce(ck, plain, mustHex(t, c.Nonce))
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if sum := sha256.Sum256([]byte(payload)); hex.EncodeToString(sum[:]) != c.PayloadSHA256 {
			t.Errorf("%d: payload sha256 %x, want %s", i, sum, c.PayloadSHA256)
		}
		if back, err := Decrypt(ck, payload); err != nil || back != plain {
			t.Errorf("%d: decrypt: %v", i, err)
		}
	}
}

func TestNIP44Invalid(t *testing.T) {
	v := loadNIP44Vectors(t)
	var ck [32]byte
	nonce := make([]byte, 32)
	for _, n := range v.V2.Invalid.EncryptMsgLengths {
		if _, err := encryptNonce(ck, strings.Repeat("a", n), nonce); err == nil {
			t.Errorf("encrypted %d bytes", n)
		}
	}
	for _, c := range v.V2.Invalid.Decrypt {
		if plain, err := Decrypt(mustKey32(t, c.ConversationKey), c.Payload); err == nil {
			t.Errorf("%s: decrypted to %q", c.Note, plain)
		}
	}
	if len(v.V2.Invalid.Decrypt) == 0 {
		t.Fatal("no vectors")
	}
}

func TestNIP44RandomNonce(t *testing.T) {
	a, _ := GenerateKey(nil)
	b, _ := GenerateKey(nil)
	ck := ConversationKey(a, b.PubKey())
	p1, err := Encrypt(ck, "same", nil)
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := Encrypt(ck, "same", nil)
	if p1 == p2 {
		t.Fatal("two encryptions share a nonce")
	}
	if got, err := Decrypt(ConversationKey(b, a.PubKey()), p1); err != nil || got != "same" {
		t.Fatalf("decrypt %q, %v", got, err)
	}
}
