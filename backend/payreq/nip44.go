// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

// NIP-44 version 2: how a seal and a gift wrap encrypt what they carry
// (spec §8.1). ECDH between the two keys gives a conversation key; each
// message draws its own keys from it and a random nonce, encrypts its
// padded plaintext with ChaCha20 and authenticates it with HMAC-SHA256.

import (
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/btcsuite/btcd/btcec/v2"
	"golang.org/x/crypto/chacha20"
)

// The NIP-44 version 2 limits. The plaintext's length takes a 2-byte
// prefix, so it is 1 to 65535 bytes; a payload is then 99 to 65603 bytes,
// or 132 to 87472 characters of base64.
const (
	nip44Version    = 2
	nip44MinPlain   = 1
	nip44MaxPlain   = 65535
	nip44MinPayload = 132
	nip44MaxPayload = 87472
	nip44MinData    = 99
	nip44MaxData    = 65603
)

var (
	errNIP44Version = errors.New("payreq: unknown encryption version")
	errNIP44Size    = errors.New("payreq: invalid encrypted payload size")
	errNIP44Length  = errors.New("payreq: plaintext must be 1 to 65535 bytes")
	errNIP44MAC     = errors.New("payreq: encrypted payload fails authentication")
	errNIP44Padding = errors.New("payreq: invalid padding")
)

// ConversationKey gives the NIP-44 key between key and pub: the unhashed
// x coordinate of their ECDH point, HKDF-extracted with salt "nip44-v2".
// It is the same from either side.
func ConversationKey(key *btcec.PrivateKey, pub *btcec.PublicKey) [32]byte {
	shared := btcec.GenerateSharedSecret(key, pub)
	prk, err := hkdf.Extract(sha256.New, shared, []byte("nip44-v2"))
	if err != nil {
		panic(err) // sha256 always extracts
	}
	var ck [32]byte
	copy(ck[:], prk)
	return ck
}

// messageKeys draws one message's ChaCha20 key and nonce and HMAC key from
// the conversation key and the message's nonce.
func messageKeys(ck [32]byte, nonce []byte) (chachaKey, chachaNonce, hmacKey []byte) {
	keys, err := hkdf.Expand(sha256.New, ck[:], string(nonce), 76)
	if err != nil {
		panic(err) // 76 bytes is well within HKDF-SHA256's limit
	}
	return keys[0:32], keys[32:44], keys[44:76]
}

// calcPaddedLen gives the padded length of an n-byte plaintext: at least
// 32, then rounded up in chunks that grow with it, so a payload's size
// tells little of its plaintext's.
func calcPaddedLen(n int) int {
	if n <= 32 {
		return 32
	}
	nextPower := 1
	for nextPower < n {
		nextPower <<= 1
	}
	chunk := 32
	if nextPower > 256 {
		chunk = nextPower / 8
	}
	return chunk * ((n-1)/chunk + 1)
}

// Encrypt encrypts plaintext under the conversation key ck, with a nonce
// drawn from r (crypto/rand when nil), and gives the base64 payload.
func Encrypt(ck [32]byte, plaintext string, r io.Reader) (string, error) {
	if r == nil {
		r = rand.Reader
	}
	nonce := make([]byte, 32)
	if _, err := io.ReadFull(r, nonce); err != nil {
		return "", fmt.Errorf("payreq: randomness: %w", err)
	}
	return encryptNonce(ck, plaintext, nonce)
}

func encryptNonce(ck [32]byte, plaintext string, nonce []byte) (string, error) {
	n := len(plaintext)
	if n < nip44MinPlain || n > nip44MaxPlain {
		return "", errNIP44Length
	}
	padded := make([]byte, 2+calcPaddedLen(n))
	binary.BigEndian.PutUint16(padded, uint16(n))
	copy(padded[2:], plaintext)

	chachaKey, chachaNonce, hmacKey := messageKeys(ck, nonce)
	if err := xorChaCha20(chachaKey, chachaNonce, padded); err != nil {
		return "", err
	}
	data := make([]byte, 0, 1+32+len(padded)+32)
	data = append(data, nip44Version)
	data = append(data, nonce...)
	data = append(data, padded...)
	data = append(data, macAAD(hmacKey, nonce, padded)...)
	return base64.StdEncoding.EncodeToString(data), nil
}

// Decrypt decrypts a NIP-44 version 2 payload under the conversation key
// ck. It checks the MAC before decrypting, and the padding after.
func Decrypt(ck [32]byte, payload string) (string, error) {
	if payload == "" || payload[0] == '#' {
		return "", errNIP44Version
	}
	if len(payload) < nip44MinPayload || len(payload) > nip44MaxPayload {
		return "", errNIP44Size
	}
	data, err := base64.StdEncoding.DecodeString(payload)
	if err != nil {
		return "", fmt.Errorf("payreq: invalid base64: %w", err)
	}
	if len(data) < nip44MinData || len(data) > nip44MaxData {
		return "", errNIP44Size
	}
	if data[0] != nip44Version {
		return "", errNIP44Version
	}
	nonce := data[1:33]
	ciphertext := data[33 : len(data)-32]
	mac := data[len(data)-32:]

	chachaKey, chachaNonce, hmacKey := messageKeys(ck, nonce)
	if !hmac.Equal(mac, macAAD(hmacKey, nonce, ciphertext)) {
		return "", errNIP44MAC
	}
	padded := make([]byte, len(ciphertext))
	copy(padded, ciphertext)
	if err := xorChaCha20(chachaKey, chachaNonce, padded); err != nil {
		return "", err
	}
	if len(padded) < 2 {
		return "", errNIP44Padding
	}
	n := int(binary.BigEndian.Uint16(padded))
	if n < nip44MinPlain || len(padded) != 2+calcPaddedLen(n) {
		return "", errNIP44Padding
	}
	return string(padded[2 : 2+n]), nil
}

// xorChaCha20 en- or decrypts b in place with ChaCha20 (RFC 8439), its
// counter starting at 0.
func xorChaCha20(key, nonce, b []byte) error {
	c, err := chacha20.NewUnauthenticatedCipher(key, nonce)
	if err != nil {
		return fmt.Errorf("payreq: chacha20: %w", err)
	}
	c.XORKeyStream(b, b)
	return nil
}

// macAAD is HMAC-SHA256 over the nonce, as associated data, then the
// ciphertext.
func macAAD(key, nonce, ciphertext []byte) []byte {
	m := hmac.New(sha256.New, key)
	m.Write(nonce)
	m.Write(ciphertext)
	return m.Sum(nil)
}
