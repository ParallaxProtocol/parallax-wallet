// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package slhref

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cloudflare/circl/sign/slhdsa"
)

type hexBytes []byte

func (h *hexBytes) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := hex.DecodeString(s)
	*h = v
	return err
}

type acvpTest struct {
	TcID       int      `json:"tcId"`
	SkSeed     hexBytes `json:"skSeed"`
	SkPrf      hexBytes `json:"skPrf"`
	PkSeed     hexBytes `json:"pkSeed"`
	Sk         hexBytes `json:"sk"`
	Pk         hexBytes `json:"pk"`
	Message    hexBytes `json:"message"`
	Context    hexBytes `json:"context"`
	AddRand    hexBytes `json:"additionalRandomness"`
	Signature  hexBytes `json:"signature"`
	TestPassed *bool    `json:"testPassed"`
}

type acvpGroup struct {
	TgID          int        `json:"tgId"`
	Deterministic bool       `json:"deterministic"`
	Interface     string     `json:"signatureInterface"`
	Tests         []acvpTest `json:"tests"`
}

type acvpFile struct {
	KeyGen []acvpGroup `json:"keyGen"`
	SigGen []acvpGroup `json:"sigGen"`
	SigVer []acvpGroup `json:"sigVer"`
}

func loadACVP(t *testing.T) *acvpFile {
	t.Helper()
	f, err := os.Open("../testdata/acvp-sha2-128s.json.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	var v acvpFile
	if err := json.NewDecoder(z).Decode(&v); err != nil {
		t.Fatal(err)
	}
	if len(v.KeyGen) == 0 || len(v.SigGen) == 0 || len(v.SigVer) == 0 {
		t.Fatal("ACVP vectors missing")
	}
	return &v
}

func TestACVPKeyGen(t *testing.T) {
	for _, g := range loadACVP(t).KeyGen {
		for _, c := range g.Tests {
			priv, pub, err := KeyGen(c.SkSeed, c.SkPrf, c.PkSeed)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(priv, c.Sk) || !bytes.Equal(pub, c.Pk) {
				t.Errorf("tc %d: keys differ", c.TcID)
			}
		}
	}
}

func TestACVPSigGen(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	n := 0
	for _, g := range loadACVP(t).SigGen {
		for _, c := range g.Tests {
			addRand := c.AddRand
			if g.Deterministic {
				addRand = c.Sk[2*N : 3*N] // PK.seed
			}
			var sig []byte
			var err error
			if g.Interface == "internal" {
				sig, err = SignInternal(c.Sk, c.Message, addRand)
			} else {
				sig, err = Sign(c.Sk, c.Message, c.Context, addRand)
			}
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(sig, c.Signature) {
				t.Errorf("tg %d tc %d: signature differs", g.TgID, c.TcID)
			}
			n++
		}
	}
	if n != 28 {
		t.Fatalf("%d signing vectors, want 28", n)
	}
}

func TestACVPSigVer(t *testing.T) {
	pass, fail := 0, 0
	for _, g := range loadACVP(t).SigVer {
		for _, c := range g.Tests {
			var ok bool
			if g.Interface == "internal" {
				ok = VerifyInternal(c.Pk, c.Message, c.Signature)
			} else {
				ok = Verify(c.Pk, c.Message, c.Signature, c.Context)
			}
			if c.TestPassed == nil || ok != *c.TestPassed {
				t.Errorf("tg %d tc %d: verify = %v, want %v", g.TgID, c.TcID, ok, c.TestPassed)
			}
			if ok {
				pass++
			} else {
				fail++
			}
		}
	}
	if pass == 0 || fail == 0 {
		t.Fatalf("vectors cover only one outcome: %d pass, %d fail", pass, fail)
	}
}

// TestMatchesCircl: the two implementations agree on random keys,
// messages, contexts and randomizers, as the signer requires.
func TestMatchesCircl(t *testing.T) {
	rounds := 3
	if testing.Short() {
		rounds = 1
	}
	for range rounds {
		seed := make([]byte, 3*N)
		rand.Read(seed)
		cpub, cpriv, err := slhdsa.GenerateKey(bytes.NewReader(seed), slhdsa.SHA2_128s)
		if err != nil {
			t.Fatal(err)
		}
		priv, pub, err := KeyGen(seed[:N], seed[N:2*N], seed[2*N:])
		if err != nil {
			t.Fatal(err)
		}
		cpk, _ := cpub.MarshalBinary()
		csk, _ := cpriv.MarshalBinary()
		if !bytes.Equal(pub, cpk) || !bytes.Equal(priv, csk) {
			t.Fatal("keys differ from circl")
		}
		msg := make([]byte, 32)
		rand.Read(msg)
		ctx := []byte("parallax/account/v1")
		opt := make([]byte, N)
		rand.Read(opt)
		want, err := slhdsa.SignRandomized(&cpriv, bytes.NewReader(opt), slhdsa.NewMessage(msg), ctx)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Sign(priv, msg, ctx, opt)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatal("signature differs from circl")
		}
		if !Verify(pub, msg, got, ctx) {
			t.Fatal("own signature doesn't verify")
		}
	}
}

// TestFaults: each injected fault changes the signature; the ones below
// the top layer still verify, which is why the wallet compares two
// computations instead of trusting verification (spec §5.4).
func TestFaults(t *testing.T) {
	seed := bytes.Repeat([]byte{7}, 3*N)
	priv, pub, _ := KeyGen(seed[:N], seed[N:2*N], seed[2*N:])
	msg := bytes.Repeat([]byte{0xab}, 32)
	ctx := []byte("parallax/account/v1")
	opt := bytes.Repeat([]byte{1}, N)
	good, _ := Sign(priv, msg, ctx, opt)
	cases := []struct {
		f        Fault
		verifies bool
	}{
		{Fault{Site: SiteAuthNode, Layer: 0}, true},
		{Fault{Site: SiteAuthNode, Layer: 3}, true},
		{Fault{Site: SiteAuthNode, Layer: d - 1}, false},
		{Fault{Site: SiteLayerRoot, Layer: 0}, false},
		{Fault{Site: SiteFORSNode}, true},
		{Fault{Site: SiteOutput}, false},
	}
	for _, c := range cases {
		bad, err := SignFaulty(priv, msg, ctx, opt, c.f)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Equal(bad, good) {
			t.Errorf("%+v: fault changed nothing", c.f)
		}
		if got := Verify(pub, msg, bad, ctx); got != c.verifies {
			t.Errorf("%+v: verifies = %v, want %v", c.f, got, c.verifies)
		}
	}
}

func TestMalformed(t *testing.T) {
	seed := bytes.Repeat([]byte{3}, 3*N)
	priv, pub, _ := KeyGen(seed[:N], seed[N:2*N], seed[2*N:])
	msg := []byte("m")
	sig, _ := Sign(priv, msg, nil, make([]byte, N))
	if !Verify(pub, msg, sig, nil) {
		t.Fatal("good signature refused")
	}
	if Verify(pub, msg, sig, []byte("x")) {
		t.Fatal("verified under another context")
	}
	if Verify(pub, msg, sig[:len(sig)-1], nil) || Verify(pub, msg, append(sig, 0), nil) {
		t.Fatal("verified a wrong-length signature")
	}
	if Verify(pub[:31], msg, sig, nil) || Verify(make([]byte, 32), msg, sig, nil) {
		t.Fatal("verified under a wrong key")
	}
	if Verify(pub, msg, sig, []byte(strings.Repeat("c", 256))) {
		t.Fatal("verified with a 256-byte context")
	}
	if _, err := Sign(priv, msg, []byte(strings.Repeat("c", 256)), make([]byte, N)); err != ErrContextLen {
		t.Fatalf("256-byte context: %v", err)
	}
	if _, err := Sign(priv[:63], msg, nil, make([]byte, N)); err != ErrKeyLen {
		t.Fatalf("short key: %v", err)
	}
	if _, err := Sign(priv, msg, nil, make([]byte, N-1)); err != ErrRandLen {
		t.Fatalf("short randomizer: %v", err)
	}
	if _, _, err := KeyGen(seed[:N-1], seed[N:2*N], seed[2*N:]); err != ErrKeyLen {
		t.Fatalf("short seed: %v", err)
	}
	// Every section of the signature matters.
	for _, off := range []int{0, N, N + forsSigLen - 1, N + forsSigLen, SignatureLen - 1} {
		bad := append([]byte(nil), sig...)
		bad[off] ^= 0x80
		if Verify(pub, msg, bad, nil) {
			t.Errorf("verified with byte %d flipped", off)
		}
	}
}

func TestBase2b(t *testing.T) {
	got := base2b([]byte{0xab, 0xcd, 0xef}, 12, 2)
	if got[0] != 0xabc || got[1] != 0xdef {
		t.Fatalf("base2b = %x", got)
	}
	got = base2b([]byte{0xa5}, 4, 2)
	if got[0] != 0xa || got[1] != 0x5 {
		t.Fatalf("base2b = %x", got)
	}
	if SignatureLen != 7856 || PublicKeyLen != 32 || PrivateKeyLen != 64 {
		t.Fatal("parameter sizes drifted")
	}
}

func BenchmarkSign(b *testing.B) {
	seed := bytes.Repeat([]byte{5}, 3*N)
	priv, _, _ := KeyGen(seed[:N], seed[N:2*N], seed[2*N:])
	msg := make([]byte, 32)
	for b.Loop() {
		Sign(priv, msg, nil, make([]byte, N))
	}
}

// TestHashesDontAllocate checks that F, H and PRF and WOTS+'s chains run
// in the ctx's own buffers: under runtime/secret every allocation is
// tracked and wiped as it's freed, and one per hash made the Linux
// build's signing twelve times slower. A signature allocates only per
// tree node and per signature part.
func TestHashesDontAllocate(t *testing.T) {
	seed := bytes.Repeat([]byte{7}, N)
	c := newCtx(seed, seed, Fault{})
	var ad adrs
	x, y := make([]byte, N), make([]byte, N)
	buf := make([]byte, 0, wlen*N)
	for name, f := range map[string]func(){
		"F":     func() { c.thash(x[:0], &ad, x, nil) },
		"H":     func() { c.thash(x[:0], &ad, x, y) },
		"PRF":   func() { c.prf(&ad) },
		"chain": func() { c.chain(buf[:0], x, 0, w-1, &ad) },
	} {
		if n := testing.AllocsPerRun(100, f); n != 0 {
			t.Errorf("%s allocates %v times a call", name, n)
		}
	}
}

// TestWipe checks that a ctx done with keeps no value it hashed.
func TestWipe(t *testing.T) {
	seed := bytes.Repeat([]byte{7}, N)
	c := newCtx(seed, bytes.Repeat([]byte{9}, N), Fault{})
	var ad adrs
	ad.setLayer(3)
	c.prf(&ad)
	c.wipe()
	if c.adc != [22]byte{} || c.sum != [32]byte{} || c.sk != [N]byte{} {
		t.Fatal("scratch left after wipe")
	}
	// The hash is back at the midstate: what it hashes next is as a fresh one's
	fresh := newCtx(seed, nil, Fault{})
	if !bytes.Equal(c.thash(nil, &ad, seed, nil), fresh.thash(nil, &ad, seed, nil)) {
		t.Fatal("hash not set back to the midstate")
	}
}
