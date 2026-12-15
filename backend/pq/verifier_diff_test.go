// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"os"
	"strconv"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/berlintest"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq/slhref"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/script/runtime"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
	"github.com/ParallaxProtocol/parallax/v2/validation/rawdb"
	"github.com/ParallaxProtocol/parallax/v2/validation/state"
	"github.com/cloudflare/circl/sign/slhdsa"
)

// Differential tests of SLH-DSA-SHA2-128s verification with the account's
// context (docs/virtual-sphincsplus-spec.md §5.1, §8, §25 item 1): the
// contract verifier the wallet pins, run in a Berlin EVM, must answer as
// circl (the wallet's VerifySLH) and the wallet's own slhref do, for
// signatures by circl and by OpenSSL, and for every mutation of them.

// evmVerifier runs the pinned SlhDsaSha2_128sVerifier's runtime code.
type evmVerifier struct {
	code  []byte
	bound uint64 // its VERIFY_GAS_BOUND
}

var evmVerifierAddr = util.BytesToAddress([]byte("slh verifier"))

func newEVMVerifier(t testing.TB) *evmVerifier {
	t.Helper()
	a, err := LoadArtifact("SlhDsaSha2_128sVerifier")
	if err != nil {
		t.Fatal(err)
	}
	v := &evmVerifier{code: a.Runtime}
	ret, _ := v.call(t, crypto.Keccak256([]byte("VERIFY_GAS_BOUND()"))[:4])
	if len(ret) != 32 {
		t.Fatalf("VERIFY_GAS_BOUND() returned %x", ret)
	}
	v.bound = util.BytesToHash(ret).Big().Uint64()
	if v.bound == 0 {
		t.Fatal("VERIFY_GAS_BOUND is 0")
	}
	return v
}

func (v *evmVerifier) call(t testing.TB, input []byte) ([]byte, uint64) {
	t.Helper()
	st, err := state.New(util.Hash{}, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
	if err != nil {
		t.Fatal(err)
	}
	st.SetCode(evmVerifierAddr, v.code)
	const gas = 30_000_000
	ret, left, err := runtime.Call(evmVerifierAddr, input, &runtime.Config{
		ChainConfig: berlintest.Config(MainnetChainID),
		State:       st,
		GasLimit:    gas,
	})
	if err != nil {
		t.Fatalf("verifier call failed (it must never revert on input): %v", err)
	}
	return ret, gas - left
}

// verify returns whether the contract accepts, and fails the test on any
// answer other than the magic value or 0xffffffff, or on gas above its bound.
func (v *evmVerifier) verify(t testing.TB, pub []byte, digest [32]byte, sig []byte) bool {
	t.Helper()
	input, err := PackVerify(pub, digest, sig)
	if err != nil {
		t.Fatal(err)
	}
	ret, used := v.call(t, input)
	if used > v.bound {
		t.Fatalf("verify used %d gas, above VERIFY_GAS_BOUND %d", used, v.bound)
	}
	if !VerifyAccepted(ret) && !bytes.Equal(ret, append([]byte{0xff, 0xff, 0xff, 0xff}, make([]byte, 28)...)) {
		t.Fatalf("verify returned %x, neither the magic value nor 0xffffffff", ret)
	}
	return VerifyAccepted(ret)
}

// agree checks that the three verifiers give `want`, naming any that don't.
func (v *evmVerifier) agree(t testing.TB, what string, pub []byte, digest [32]byte, sig []byte, want bool) {
	t.Helper()
	got := map[string]bool{
		"contract": v.verify(t, AccountKey(pub), digest, sig),
		"circl":    VerifySLH(AccountKey(pub), digest, sig),
		"slhref":   slhref.Verify(pub, digest[:], sig, []byte(Context)),
	}
	for name, ok := range got {
		if ok != want {
			t.Errorf("%s: %s says %v, want %v (contract %v, circl %v, slhref %v)",
				what, name, ok, want, got["contract"], got["circl"], got["slhref"])
		}
	}
}

// circlSign signs a digest with the account's context under the key a
// 48-byte seed gives, with a 16-byte randomizer.
func circlSign(t testing.TB, seed, opt []byte, digest [32]byte, ctx string) (pub, sig []byte) {
	t.Helper()
	cpub, cpriv, err := slhdsa.GenerateKey(bytes.NewReader(seed), slhdsa.SHA2_128s)
	if err != nil {
		t.Fatal(err)
	}
	pub, _ = cpub.MarshalBinary()
	sig, err = slhdsa.SignRandomized(&cpriv, bytes.NewReader(opt), slhdsa.NewMessage(digest[:]), []byte(ctx))
	if err != nil {
		t.Fatal(err)
	}
	return pub, sig
}

func randBytes(n int) []byte {
	b := make([]byte, n)
	rand.Read(b)
	return b
}

// TestVerifiersAgree: random keys, digests and randomizers. Each signature
// is accepted by all three, and refused by all three once mutated: a bit of
// it, of the key or of the digest, or signed under another context.
// PQ_DIFF_ROUNDS sets the number of keys (default 4; 1 with -short).
func TestVerifiersAgree(t *testing.T) {
	rounds := 4
	if testing.Short() {
		rounds = 1
	}
	if s := os.Getenv("PQ_DIFF_ROUNDS"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			t.Fatalf("PQ_DIFF_ROUNDS=%q", s)
		}
		rounds = n
	}
	v := newEVMVerifier(t)
	for r := range rounds {
		seed, opt := randBytes(slhSeedLen), randBytes(16)
		digest := [32]byte(randBytes(32))
		pub, sig := circlSign(t, seed, opt, digest, Context)
		what := func(s string) string { return "round " + strconv.Itoa(r) + ": " + s }
		v.agree(t, what("circl's signature"), pub, digest, sig, true)

		for i := range 8 {
			at := int(randBytes(2)[0])<<8 | int(randBytes(1)[0])
			at %= len(sig)
			bad := bytes.Clone(sig)
			bad[at] ^= 1 << (i % 8)
			v.agree(t, what("signature byte "+strconv.Itoa(at)+" changed"), pub, digest, bad, false)
		}
		badPub := bytes.Clone(pub)
		k := int(randBytes(1)[0]) % 256
		badPub[k/8] ^= 1 << (k % 8)
		v.agree(t, what("key bit "+strconv.Itoa(k)+" flipped"), badPub, digest, sig, false)
		badDigest := digest
		badDigest[k/8] ^= 1 << (k % 8)
		v.agree(t, what("digest bit "+strconv.Itoa(k)+" flipped"), pub, badDigest, sig, false)
		_, other := circlSign(t, seed, opt, digest, "parallax/account/v2")
		v.agree(t, what("signed with context v2"), pub, digest, other, false)
		v.agree(t, what("signature cut short"), pub, digest, sig[:len(sig)-1], false)
		// The key carries the context: the bare public key (the empty
		// context), or one carrying another, refuses the signature, the
		// contract and VerifySLH alike, and the contract takes the
		// signature made under v2 with the key that carries v2.
		for _, key := range [][]byte{pub, append(bytes.Clone(pub), "parallax/account/v2"...)} {
			if v.verify(t, key, digest, sig) || VerifySLH(key, digest, sig) {
				t.Errorf("%s: a key with context %q took the account context's signature", what(""), key[SLHPublicKeyLen:])
			}
		}
		if !v.verify(t, append(bytes.Clone(pub), "parallax/account/v2"...), digest, other) {
			t.Error(what("the contract refused v2's signature under the key carrying v2"))
		}
	}
}

// FuzzVerifiersAgree signs with the fuzzer's key seed, digest and
// randomizer, then changes one bit of the signature, key or digest at
// `at` (none past their end): the three verifiers must give the same
// answer, acceptance exactly when nothing changed. go test runs the seeds;
// go test -fuzz FuzzVerifiersAgree searches further.
func FuzzVerifiersAgree(f *testing.F) {
	f.Add(bytes.Repeat([]byte{7}, slhSeedLen), bytes.Repeat([]byte{1}, 32), make([]byte, 16), uint16(0xffff), uint8(0))
	f.Add(bytes.Repeat([]byte{7}, slhSeedLen), bytes.Repeat([]byte{1}, 32), make([]byte, 16), uint16(0), uint8(3))
	f.Add(bytes.Repeat([]byte{9}, slhSeedLen), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{5}, 16), uint16(7855), uint8(7))
	f.Add(bytes.Repeat([]byte{9}, slhSeedLen), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{5}, 16), uint16(7856+31), uint8(0))
	f.Add(bytes.Repeat([]byte{9}, slhSeedLen), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{5}, 16), uint16(7856+32+31), uint8(1))
	v := newEVMVerifier(f)
	f.Fuzz(func(t *testing.T, seed, digestIn, opt []byte, at uint16, bit uint8) {
		seed = fit(seed, slhSeedLen)
		digest := [32]byte(fit(digestIn, 32))
		pub, sig := circlSign(t, seed, fit(opt, 16), digest, Context)
		pos := int(at)
		mask := byte(1) << (bit % 8)
		switch {
		case pos < len(sig):
			sig[pos] ^= mask
		case pos < len(sig)+len(pub):
			pub[pos-len(sig)] ^= mask
		case pos < len(sig)+len(pub)+32:
			digest[pos-len(sig)-len(pub)] ^= mask
		default:
			v.agree(t, "unchanged", pub, digest, sig, true)
			return
		}
		v.agree(t, "bit "+strconv.Itoa(int(bit%8))+" at "+strconv.Itoa(pos)+" flipped", pub, digest, sig, false)
	})
}

// fit pads with zeros or cuts to n bytes.
func fit(b []byte, n int) []byte {
	out := make([]byte, n)
	copy(out, b)
	return out
}

// TestOpenSSLVectors: OpenSSL's signatures (testdata/openssl-sha2-128s.json,
// made by testdata/gen_openssl.py): the three verifiers accept the valid
// ones and refuse the others (another context, no context, another digest).
func TestOpenSSLVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/openssl-sha2-128s.json")
	if err != nil {
		t.Fatal(err)
	}
	var file struct {
		Source  string `json:"source"`
		Count   int    `json:"count"`
		Vectors []struct {
			PK        hexutil.Bytes `json:"pk"`
			Digest    hexutil.Bytes `json:"digest"`
			Signature hexutil.Bytes `json:"signature"`
			Valid     bool          `json:"valid"`
			Note      string        `json:"note"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatal(err)
	}
	if file.Count == 0 || file.Count != len(file.Vectors) {
		t.Fatalf("count %d, %d vectors", file.Count, len(file.Vectors))
	}
	v := newEVMVerifier(t)
	valid := 0
	for _, x := range file.Vectors {
		if len(x.Digest) != 32 {
			t.Fatalf("%s: %d-byte digest", x.Note, len(x.Digest))
		}
		v.agree(t, file.Source+", "+x.Note, x.PK, [32]byte(x.Digest), x.Signature, x.Valid)
		if x.Valid {
			valid++
		}
	}
	if valid == 0 || valid == len(file.Vectors) {
		t.Fatalf("%d of %d vectors valid: want both kinds", valid, len(file.Vectors))
	}
}
