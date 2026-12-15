// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/hex"
	"errors"
	"go/parser"
	"go/token"
	"io/fs"
	"math/big"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/internal/pqfault"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq/slhref"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/cloudflare/circl/sign/slhdsa"
)

// resetLatch undoes a test's deliberate fault; a real one lasts until the
// process ends.
func resetLatch(t *testing.T) {
	t.Helper()
	t.Cleanup(pqfault.Reset)
}

func katKey(t *testing.T) *SLHKey {
	t.Helper()
	okm, err := SLHSeed(katSeed(t), MainnetChainID, Own, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(okm)
	k, err := NewSLHKey(okm)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func TestSLHKeyMatchesERC8499(t *testing.T) {
	k := katKey(t)
	if got := hex.EncodeToString(k.Public()); got != "9feb56347e8b95e5c18e1879d3ecf3bd8aa1a5ce8e63e5240b7521b3648b8298" {
		t.Fatalf("pk = %s", got)
	}
	for _, n := range []int{0, 47, 49} {
		if _, err := NewSLHKey(make([]byte, n)); !errors.Is(err, ErrMaterialLen) {
			t.Fatalf("%d bytes of material: %v", n, err)
		}
	}
}

func TestSignVerify(t *testing.T) {
	k := katKey(t)
	digest := [32]byte{1, 2, 3}
	opt := bytes.Repeat([]byte{9}, 16)
	s1, err := k.Sign(digest, opt)
	if err != nil {
		t.Fatal(err)
	}
	if len(s1) != SLHSignatureLen {
		t.Fatalf("signature is %d bytes", len(s1))
	}
	s2, _ := k.Sign(digest, opt)
	if !bytes.Equal(s1, s2) {
		t.Fatal("same randomizer, different signatures")
	}
	s3, err := k.Sign(digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(s1, s3) {
		t.Fatal("a fresh randomizer gave the same signature")
	}
	if !VerifySLH(AccountKey(k.Public()), digest, s1) || !VerifySLH(AccountKey(k.Public()), digest, s3) {
		t.Fatal("signature doesn't verify")
	}
	if VerifySLH(AccountKey(k.Public()), [32]byte{1, 2, 4}, s1) {
		t.Fatal("verified another digest")
	}
	// The context is part of what's signed: plain FIPS 205 with no context
	// doesn't accept it.
	if slhref.Verify(k.Public(), digest[:], s1, nil) {
		t.Fatal("verified without the context")
	}
	if _, err := k.Sign(digest, make([]byte, 15)); err == nil {
		t.Fatal("15-byte randomizer accepted")
	}
	k.Wipe()
	if _, err := k.Sign(digest, opt); !errors.Is(err, ErrKeyWiped) {
		t.Fatalf("wiped key: %v", err)
	}
}

// TestFaultsCaught: every injected fault, including those whose signature
// still verifies, is caught; nothing is released; and nothing signs
// again until restart (spec §5.4, §25 item 5).
func TestFaultsCaught(t *testing.T) {
	for _, f := range []slhref.Fault{
		{Site: slhref.SiteAuthNode, Layer: 0}, // still verifies
		{Site: slhref.SiteFORSNode},           // still verifies
		{Site: slhref.SiteLayerRoot, Layer: 2},
		{Site: slhref.SiteOutput},
	} {
		t.Run("", func(t *testing.T) {
			resetLatch(t)
			k := katKey(t)
			pqfault.Inject(f)
			sig, err := k.Sign([32]byte{7}, nil)
			if !errors.Is(err, ErrSigningFault) || sig != nil {
				t.Fatalf("fault %+v: sig %d bytes, err %v", f, len(sig), err)
			}
			if !FaultLatched() {
				t.Fatal("fault didn't latch")
			}
			if _, err := k.Sign([32]byte{7}, nil); !errors.Is(err, ErrFaultLatched) {
				t.Fatalf("signed after a fault: %v", err)
			}
			okm, _ := SLHSeed(katSeed(t), MainnetChainID, Own, 0, 0)
			if _, err := NewSLHKey(okm); !errors.Is(err, ErrFaultLatched) {
				t.Fatalf("made a key after a fault: %v", err)
			}
			ek, _ := crypto.GenerateKey()
			if _, err := SignECDSA(ek, [32]byte{}); !errors.Is(err, ErrFaultLatched) {
				t.Fatalf("ECDSA signed after a fault: %v", err)
			}
		})
	}
}

// TestVerificationFailureCaught: two agreeing computations that don't
// verify (a persistent fault) are still refused.
func TestVerificationFailureCaught(t *testing.T) {
	resetLatch(t)
	k := katKey(t)
	saved := verifyFn
	verifyFn = func(_, _, _ []byte) bool { return false }
	defer func() { verifyFn = saved }()
	if _, err := k.Sign([32]byte{}, nil); !errors.Is(err, ErrSigningFault) {
		t.Fatalf("err = %v", err)
	}
}

func TestInjectedFaultIsOneShot(t *testing.T) {
	resetLatch(t)
	pqfault.Inject(slhref.Fault{Site: slhref.SiteOutput})
	k := katKey(t) // key generation doesn't consume it
	if _, err := k.Sign([32]byte{}, nil); !errors.Is(err, ErrSigningFault) {
		t.Fatalf("err = %v", err)
	}
	faultLatched.Store(false)
	if _, err := k.Sign([32]byte{}, nil); err != nil {
		t.Fatalf("fault fired twice: %v", err)
	}
}

func TestConcurrentSigning(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	k := katKey(t)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			d := [32]byte{byte(i)}
			s, err := k.Sign(d, nil)
			if err != nil || !VerifySLH(AccountKey(k.Public()), d, s) {
				t.Errorf("concurrent sign %d: %v", i, err)
			}
		})
	}
	wg.Wait()
}

func TestSignECDSA(t *testing.T) {
	key, _ := crypto.GenerateKey()
	want := crypto.PubkeyToAddress(key.PublicKey)
	for i := range 32 {
		d := [32]byte{byte(i), 0xee}
		sig, err := SignECDSA(key, d)
		if err != nil {
			t.Fatal(err)
		}
		if sig[64] != 27 && sig[64] != 28 {
			t.Fatalf("v = %d", sig[64])
		}
		if new(big.Int).SetBytes(sig[32:64]).Cmp(secp256k1HalfN) > 0 {
			t.Fatal("high s")
		}
		got, err := RecoverECDSA(d, sig)
		if err != nil || got != want {
			t.Fatalf("recovered %s, %v; want %s", got, err, want)
		}
	}
}

func TestECDSAFaultCaught(t *testing.T) {
	key, _ := crypto.GenerateKey()
	other, _ := crypto.GenerateKey()
	saved := ecdsaSignFn
	defer func() { ecdsaSignFn = saved }()

	// The two computations disagree.
	resetLatch(t)
	var mu sync.Mutex
	calls := 0
	ecdsaSignFn = func(h []byte, k *ecdsa.PrivateKey) ([]byte, error) {
		s, err := saved(h, k)
		mu.Lock()
		defer mu.Unlock()
		if calls++; calls == 2 {
			s[10] ^= 1
		}
		return s, err
	}
	if _, err := SignECDSA(key, [32]byte{1}); !errors.Is(err, ErrSigningFault) {
		t.Fatalf("disagreement: %v", err)
	}
	faultLatched.Store(false)

	// Both agree, on a signature that recovers to someone else.
	ecdsaSignFn = func(h []byte, _ *ecdsa.PrivateKey) ([]byte, error) { return saved(h, other) }
	if _, err := SignECDSA(key, [32]byte{1}); !errors.Is(err, ErrSigningFault) {
		t.Fatalf("wrong signer: %v", err)
	}
}

func TestNormalizeECDSA(t *testing.T) {
	key, _ := crypto.GenerateKey()
	want := crypto.PubkeyToAddress(key.PublicKey)
	d := [32]byte{5}
	raw, _ := crypto.Sign(d[:], key) // v ∈ {0, 1}, low s
	// A device's high-s twin: s' = n − s, v flipped.
	high := bytes.Clone(raw)
	s := new(big.Int).SetBytes(high[32:64])
	new(big.Int).Sub(secp256k1N, s).FillBytes(high[32:64])
	high[64] ^= 1

	for name, in := range map[string][]byte{"low v01": raw, "high v01": high} {
		for _, add := range []byte{0, 27} {
			sig := bytes.Clone(in)
			sig[64] += add
			out, err := NormalizeECDSA(sig)
			if err != nil {
				t.Fatalf("%s+%d: %v", name, add, err)
			}
			got, err := RecoverECDSA(d, out)
			if err != nil || got != want {
				t.Fatalf("%s+%d: recovered %s, %v", name, add, got, err)
			}
		}
	}
	// The account refuses a high s; normalising is the wallet's job.
	high27 := bytes.Clone(high)
	high27[64] += 27
	if _, err := RecoverECDSA(d, high27); !errors.Is(err, ErrBadSignature) {
		t.Fatalf("high s recovered: %v", err)
	}
	bad := func(mut func([]byte)) []byte { b := bytes.Clone(raw); mut(b); return b }
	for name, sig := range map[string][]byte{
		"v 2":     bad(func(b []byte) { b[64] = 2 }),
		"v 29":    bad(func(b []byte) { b[64] = 29 }),
		"r 0":     bad(func(b []byte) { clear(b[:32]) }),
		"s 0":     bad(func(b []byte) { clear(b[32:64]) }),
		"s n":     bad(func(b []byte) { secp256k1N.FillBytes(b[32:64]) }),
		"r n":     bad(func(b []byte) { secp256k1N.FillBytes(b[:32]) }),
		"64 long": raw[:64],
	} {
		if _, err := NormalizeECDSA(sig); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := RecoverECDSA(d, raw); !errors.Is(err, ErrBadSignature) {
		t.Fatal("v 0 accepted by the account check")
	}
}

// TestWipeCirclKey: wipeCircl clears the SK.seed and SK.prf circl's
// PrivateKey keeps, and only those. It fails if a circl update moves them
// where wipeCircl doesn't look.
func TestWipeCirclKey(t *testing.T) {
	typ := reflect.TypeFor[slhdsa.PrivateKey]()
	for _, name := range circlSecretFields {
		f, ok := typ.FieldByName(name)
		if !ok || f.Type != reflect.TypeFor[[]byte]() {
			t.Fatalf("circl's PrivateKey has no []byte %s: wipeCircl clears nothing", name)
		}
	}
	k := katKey(t)
	k.mu.Lock()
	enc := bytes.Clone(k.priv)
	k.mu.Unlock()
	var sk slhdsa.PrivateKey
	sk.ID = slhdsa.SHA2_128s
	if err := sk.UnmarshalBinary(enc); err != nil {
		t.Fatal(err)
	}
	wipeCircl(&sk)
	got, err := sk.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got[:2*slhref.N], make([]byte, 2*slhref.N)) {
		t.Fatal("SK.seed and SK.prf survived the wipe")
	}
	if !bytes.Equal(got[2*slhref.N:], enc[2*slhref.N:]) {
		t.Fatal("the wipe touched the public key")
	}
}

// TestKeyGenAndSignWipeCircl: key generation and signing each wipe the
// circl key they made (wipeCirclFn), which held SK.seed and SK.prf until
// then: none is left to the garbage collector holding them.
func TestKeyGenAndSignWipeCircl(t *testing.T) {
	var mu sync.Mutex
	var calls, held, wiped int
	secret := func(sk *slhdsa.PrivateKey) bool {
		v := reflect.ValueOf(sk).Elem()
		for _, name := range circlSecretFields {
			if b := v.FieldByName(name).Bytes(); len(b) > 0 && !bytes.Equal(b, make([]byte, len(b))) {
				return true
			}
		}
		return false
	}
	wipeCirclFn = func(sk *slhdsa.PrivateKey) {
		before := secret(sk)
		wipeCircl(sk)
		after := secret(sk)
		mu.Lock()
		defer mu.Unlock()
		calls++
		if before {
			held++
		}
		if !after {
			wiped++
		}
	}
	t.Cleanup(func() { wipeCirclFn = wipeCircl })
	count := func() (int, int, int) {
		mu.Lock()
		defer mu.Unlock()
		c, h, w := calls, held, wiped
		calls, held, wiped = 0, 0, 0
		return c, h, w
	}

	k := katKey(t)
	if c, h, w := count(); c != 1 || h != 1 || w != 1 {
		t.Fatalf("key generation: %d wipes, %d of a key holding its secrets, %d left clear", c, h, w)
	}
	if _, err := k.Sign([32]byte{1}, nil); err != nil {
		t.Fatal(err)
	}
	if c, h, w := count(); c != 1 || h != 1 || w != 1 {
		t.Fatalf("signing: %d wipes, %d of a key holding its secrets, %d left clear", c, h, w)
	}
}

// TestReportFault: a fault the caller found latches as a signing fault
// does: nothing signs until the wallet restarts.
func TestReportFault(t *testing.T) {
	k := katKey(t)
	resetLatch(t)
	if err := ReportFault(); !errors.Is(err, ErrSigningFault) {
		t.Fatalf("ReportFault = %v", err)
	}
	if !FaultLatched() {
		t.Fatal("not latched")
	}
	if _, err := k.Sign([32]byte{1}, nil); !errors.Is(err, ErrFaultLatched) {
		t.Fatalf("signing after a reported fault: %v", err)
	}
}

// TestFaultHooksOnlyInTests: clearing the fault latch and injecting a
// fault (pqfault) is reachable from no production code but the signer's
// own use: a real fault lasts until the process ends.
func TestFaultHooksOnlyInTests(t *testing.T) {
	const hooks = `"github.com/ParallaxProtocol/parallax-wallet/backend/internal/pqfault"`
	allowed := map[string]bool{filepath.Join("..", "pq", "signer.go"): true}
	n := 0
	err := filepath.WalkDir("..", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path == filepath.Join("..", "internal", "pqfault") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			if imp.Path.Value == hooks {
				if !allowed[path] {
					t.Errorf("%s imports pqfault", path)
				}
				n++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pqfault imported by %d production files, want only the signer", n)
	}
}
