// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"math/big"
	"reflect"
	"sync"

	"github.com/ParallaxProtocol/parallax-wallet/backend/internal/pqfault"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq/slhref"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/cloudflare/circl/sign/slhdsa"
)

// Signing (spec §5). A single SLH-DSA signature computed with a fault, by
// Rowhammer or a flipped bit in non-ECC memory, can let anyone who sees
// it forge signatures, and may still verify. Every key and signature is
// therefore computed twice, by circl and by slhref, an independent
// implementation, in their own goroutines from their own copies, and
// released only if the two agree byte for byte and then verify. Any
// disagreement latches: no SLH-DSA or ECDSA signature leaves this process
// again until it restarts. Deterministic ECDSA leaks its key from one
// faulty signature too, so it is likewise signed twice and compared.

// Context is the SLH-DSA context string (spec §5.1), 19 bytes.
const Context = "parallax/account/v1"

// Sizes of the version 1 scheme's keys and signatures.
const (
	SLHPublicKeyLen = slhref.PublicKeyLen            // 32
	AccountKeyLen   = SLHPublicKeyLen + len(Context) // 51
	SLHSignatureLen = slhref.SignatureLen            // 7,856
	ECDSASigLen     = 65
	optRandLen      = slhref.N
)

var (
	// ErrSigningFault: the two computations disagreed, or the result
	// didn't verify. The UI tells the user the computer may have a memory
	// fault.
	ErrSigningFault = errors.New("pq: signing stopped: this computer may have a memory fault; nothing was released")
	// ErrFaultLatched: an earlier fault stopped all signing until the
	// wallet restarts.
	ErrFaultLatched = errors.New("pq: signing is off until the wallet restarts, after a possible memory fault")
	ErrKeyWiped     = errors.New("pq: the signing key was wiped")
	ErrMaterialLen  = errors.New("pq: SLH-DSA key material must be 48 bytes")
	ErrBadSignature = errors.New("pq: malformed ECDSA signature")
)

// faultLatched is process-wide: a fault may come from the machine, not
// the key, so no key signs again until restart. It lives in pqfault, with
// the fault injection tests use, so neither is part of this package's API.
var faultLatched = &pqfault.Latched

// FaultLatched reports whether a signing fault stopped all signing.
func FaultLatched() bool { return faultLatched.Load() }

func latch() error {
	faultLatched.Store(true)
	return ErrSigningFault
}

// ReportFault latches as a signing fault does, for a fault the caller found
// itself: two derivations of an account's keys that disagree, or keys that
// no longer give the record made with them. Nothing signs again until the
// wallet restarts. It returns ErrSigningFault.
func ReportFault() error { return latch() }

// verifyFn is the final, separate check (spec §5.4 step 2); a test
// replaces it to check that a verification failure alone stops release.
var verifyFn = func(pub, msg, sig []byte) bool {
	var pk slhdsa.PublicKey
	pk.ID = slhdsa.SHA2_128s
	if pk.UnmarshalBinary(pub) != nil {
		return false
	}
	return slhdsa.Verify(&pk, slhdsa.NewMessage(msg), sig, []byte(Context))
}

// SLHKey is an SLH-DSA-SHA2-128s key pair, held as FIPS 205's encodings
// (private: SK.seed ‖ SK.prf ‖ PK.seed ‖ PK.root). Wipe clears this copy.
// Each key generation and signature works on copies of its own, which are
// cleared as it ends: the material, the encodings, and circl's PrivateKey
// (wipeCircl). What can't be reached stays on the heap until the garbage
// collector reuses it: the HMAC state PRF_msg keys with SK.prf in both
// implementations, and whatever the Go runtime copied while moving stacks.
type SLHKey struct {
	mu   sync.Mutex
	priv []byte
	pub  []byte
}

// NewSLHKey generates the key from an SLHSeed's 48 bytes, twice (circl
// and slhref), and accepts it only if both agree (spec §5.4).
func NewSLHKey(material []byte) (*SLHKey, error) {
	if faultLatched.Load() {
		return nil, ErrFaultLatched
	}
	if len(material) != slhSeedLen {
		return nil, ErrMaterialLen
	}
	var (
		wg          sync.WaitGroup
		cPriv, cPub []byte
		rPriv, rPub []byte
		cErr, rErr  error
		matA, matB  = bytes.Clone(material), bytes.Clone(material)
	)
	wg.Go(func() {
		defer clear(matA)
		r, err := NewKeyReader(matA)
		if err != nil {
			cErr = err
			return
		}
		pub, priv, err := slhdsa.GenerateKey(r, slhdsa.SHA2_128s)
		defer wipeCirclFn(&priv)
		if err != nil {
			cErr = err
			return
		}
		cPriv, cErr = priv.MarshalBinary()
		if cErr == nil {
			cPub, cErr = pub.MarshalBinary()
		}
	})
	wg.Go(func() {
		defer clear(matB)
		rPriv, rPub, rErr = slhref.KeyGen(matB[:slhref.N], matB[slhref.N:2*slhref.N], matB[2*slhref.N:])
	})
	wg.Wait()
	defer clear(cPriv)
	if cErr != nil || rErr != nil {
		clear(rPriv)
		return nil, errors.Join(cErr, rErr)
	}
	if subtle.ConstantTimeCompare(cPriv, rPriv) != 1 || !bytes.Equal(cPub, rPub) {
		clear(rPriv)
		return nil, latch()
	}
	return &SLHKey{priv: rPriv, pub: rPub}, nil
}

// wipeCirclFn is what key generation and signing wipe circl's key with: a
// test wraps it to see that each does.
var wipeCirclFn = wipeCircl

// circlSecretFields are the slices in which circl's PrivateKey keeps
// SK.seed and SK.prf (circl v1.6.4 sign/slhdsa/keys.go).
var circlSecretFields = []string{"seed", "prfKey"}

// wipeCircl clears the SK.seed and SK.prf a circl PrivateKey holds in its
// own unexported slices, which circl gives no way to clear. reflect's
// Bytes reaches an unexported []byte field's backing array; if a circl
// update renames or retypes the fields, this finds nothing to clear, and
// TestWipeCirclKey fails.
func wipeCircl(sk *slhdsa.PrivateKey) {
	v := reflect.ValueOf(sk).Elem()
	for _, name := range circlSecretFields {
		f := v.FieldByName(name)
		if f.IsValid() && f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.Uint8 {
			clear(f.Bytes())
		}
	}
}

// Public is the 32-byte public key PK.seed ‖ PK.root.
func (k *SLHKey) Public() []byte {
	k.mu.Lock()
	defer k.mu.Unlock()
	return bytes.Clone(k.pub)
}

// Wipe clears the private key; the key can't sign afterwards.
func (k *SLHKey) Wipe() {
	k.mu.Lock()
	defer k.mu.Unlock()
	clear(k.priv)
	k.priv = nil
}

// Sign signs a 32-byte digest, pure and hedged with the spec's context,
// with the fault countermeasure. optRand is the 16-byte randomizer; nil
// draws a fresh one. The same optRand always gives the same signature.
func (k *SLHKey) Sign(digest [32]byte, optRand []byte) ([]byte, error) {
	if faultLatched.Load() {
		return nil, ErrFaultLatched
	}
	if optRand == nil {
		optRand = make([]byte, optRandLen)
		if _, err := rand.Read(optRand); err != nil {
			return nil, err
		}
	}
	if len(optRand) != optRandLen {
		return nil, slhref.ErrRandLen
	}
	k.mu.Lock()
	if k.priv == nil {
		k.mu.Unlock()
		return nil, ErrKeyWiped
	}
	privA, privB, pub := bytes.Clone(k.priv), bytes.Clone(k.priv), bytes.Clone(k.pub)
	k.mu.Unlock()

	fault, _ := pqfault.Take()
	var (
		wg         sync.WaitGroup
		sigA, sigB []byte
		errA, errB error
	)
	ctx := []byte(Context)
	wg.Go(func() {
		defer clear(privA)
		var sk slhdsa.PrivateKey
		defer wipeCirclFn(&sk)
		sk.ID = slhdsa.SHA2_128s
		if errA = sk.UnmarshalBinary(privA); errA != nil {
			return
		}
		sigA, errA = slhdsa.SignRandomized(&sk, bytes.NewReader(bytes.Clone(optRand)), slhdsa.NewMessage(bytes.Clone(digest[:])), ctx)
	})
	wg.Go(func() {
		defer clear(privB)
		sigB, errB = slhref.SignFaulty(privB, bytes.Clone(digest[:]), ctx, bytes.Clone(optRand), fault)
	})
	wg.Wait()
	if errA != nil || errB != nil {
		clear(sigA)
		clear(sigB)
		return nil, errors.Join(errA, errB)
	}
	if len(sigA) != SLHSignatureLen || !bytes.Equal(sigA, sigB) || !verifyFn(pub, digest[:], sigA) {
		clear(sigA)
		clear(sigB)
		return nil, latch()
	}
	clear(sigB)
	return sigA, nil
}

// AccountKey is the key an account stores and the verifier takes (spec
// §8): the SLH-DSA public key PK.seed ‖ PK.root, then Context. The
// verifier signs under whatever context the key carries; the wallet only
// ever makes, and only accepts, keys that carry its own.
func AccountKey(slhPub []byte) []byte {
	return append(bytes.Clone(slhPub[:len(slhPub):len(slhPub)]), Context...)
}

// SplitAccountKey returns the SLH-DSA public key of an account key, and
// false unless it is AccountKeyLen bytes ending in Context.
func SplitAccountKey(key []byte) (slhPub []byte, ok bool) {
	if len(key) != AccountKeyLen || string(key[SLHPublicKeyLen:]) != Context {
		return nil, false
	}
	return key[:SLHPublicKeyLen], true
}

// VerifySLH checks an SLH-DSA-SHA2-128s signature over a digest under an
// account key (AccountKey): false for a key with any context but Context.
func VerifySLH(key []byte, digest [32]byte, sig []byte) bool {
	pub, ok := SplitAccountKey(key)
	return ok && len(sig) == SLHSignatureLen && verifyFn(pub, digest[:], sig)
}

var (
	secp256k1N     = crypto.S256().Params().N
	secp256k1HalfN = new(big.Int).Rsh(secp256k1N, 1)
)

// ecdsaSignFn signs a digest; a test replaces it to inject a fault.
var ecdsaSignFn = crypto.Sign

// SignECDSA signs a digest with the ECDSA leg's software key (spec §5.2):
// twice, compared, and recovered to the key's address before release.
// The result is r ‖ s ‖ v with v ∈ {27, 28} and a low s.
func SignECDSA(key *ecdsa.PrivateKey, digest [32]byte) ([]byte, error) {
	if faultLatched.Load() {
		return nil, ErrFaultLatched
	}
	var (
		wg         sync.WaitGroup
		s1, s2     []byte
		err1, err2 error
	)
	wg.Go(func() { s1, err1 = ecdsaSignFn(bytes.Clone(digest[:]), key) })
	wg.Go(func() { s2, err2 = ecdsaSignFn(bytes.Clone(digest[:]), key) })
	wg.Wait()
	if err1 != nil || err2 != nil {
		return nil, errors.Join(err1, err2)
	}
	if !bytes.Equal(s1, s2) || len(s1) != ECDSASigLen {
		return nil, latch()
	}
	s1[64] += 27
	addr, err := RecoverECDSA(digest, s1)
	if err != nil || addr != crypto.PubkeyToAddress(key.PublicKey) {
		return nil, latch()
	}
	return s1, nil
}

// NormalizeECDSA turns a device's signature into the form the account
// accepts: v ∈ {27, 28} (from 0, 1, 27 or 28) and a low s, by s' = n − s
// with v flipped (spec §5.2).
func NormalizeECDSA(sig []byte) ([]byte, error) {
	if len(sig) != ECDSASigLen {
		return nil, ErrBadSignature
	}
	out := bytes.Clone(sig)
	v := out[64]
	switch v {
	case 0, 1:
		v += 27
	case 27, 28:
	default:
		return nil, ErrBadSignature
	}
	r, s := new(big.Int).SetBytes(out[:32]), new(big.Int).SetBytes(out[32:64])
	if r.Sign() == 0 || s.Sign() == 0 || r.Cmp(secp256k1N) >= 0 || s.Cmp(secp256k1N) >= 0 {
		return nil, ErrBadSignature
	}
	if s.Cmp(secp256k1HalfN) > 0 {
		s.Sub(secp256k1N, s)
		s.FillBytes(out[32:64])
		v = 55 - v // 27 ↔ 28
	}
	out[64] = v
	return out, nil
}

// RecoverECDSA is the account's ECDSA check (spec §5.2): v ∈ {27, 28}, a
// low s, and a recovered address that isn't zero.
func RecoverECDSA(digest [32]byte, sig []byte) (util.Address, error) {
	if len(sig) != ECDSASigLen || (sig[64] != 27 && sig[64] != 28) {
		return util.Address{}, ErrBadSignature
	}
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:64])
	if !crypto.ValidateSignatureValues(sig[64]-27, r, s, true) {
		return util.Address{}, ErrBadSignature
	}
	raw := bytes.Clone(sig)
	raw[64] -= 27
	pub, err := crypto.SigToPub(digest[:], raw)
	if err != nil {
		return util.Address{}, ErrBadSignature
	}
	addr := crypto.PubkeyToAddress(*pub)
	if addr == (util.Address{}) {
		return util.Address{}, ErrBadSignature
	}
	return addr, nil
}
