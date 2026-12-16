// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

// Package slhref is a minimal, straightforward implementation of
// SLH-DSA-SHA2-128s (FIPS 205), written from the standard's pseudocode and
// sharing no code with circl. The wallet signs with circl and with this
// package, from the same key and randomizer, and releases a signature only
// if the two agree byte for byte (docs/virtual-sphincsplus-spec.md §5.4): a fault in one
// computation, even one whose signature still verifies, can't then reach
// the network.
//
// It favours clarity over speed, and is not constant-time beyond what
// SHA-256 itself is; it only ever runs beside circl, on keys the wallet
// already holds.
package slhref

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding"
	"encoding/binary"
	"errors"
	"hash"
)

// SLH-DSA-SHA2-128s parameters (FIPS 205, Table 2).
const (
	N             = 16 // security parameter, bytes
	h             = 63 // hypertree height
	d             = 7  // hypertree layers
	hp            = 9  // XMSS tree height, h/d
	a             = 12 // FORS tree height
	k             = 14 // FORS trees
	lgw           = 4
	w             = 1 << lgw
	m             = 30                // H_msg output, bytes
	len1          = 2 * N             // 8n / lg w
	len2          = 3                 // floor(log2(len1·(w−1)) / lg w) + 1
	wlen          = len1 + len2       // WOTS+ chains
	mdLen         = (k*a + 7) / 8     // 21
	treeIdxLen    = (h - hp + 7) / 8  // 7
	leafIdxLen    = (hp + 7) / 8      // 2
	wotsSigLen    = wlen * N          // 560
	xmssSigLen    = wotsSigLen + hp*N // 704
	forsSigLen    = k * (a + 1) * N   // 2912
	htSigLen      = d * xmssSigLen    // 4928
	PublicKeyLen  = 2 * N
	PrivateKeyLen = 4 * N
	SignatureLen  = N + forsSigLen + htSigLen // 7856
)

// Address types (FIPS 205 §4.2).
const (
	wotsHash  = 0
	wotsPK    = 1
	tree      = 2
	forsTree  = 3
	forsRoots = 4
	wotsPRF   = 5
	forsPRF   = 6
)

var (
	ErrKeyLen     = errors.New("slhref: wrong key length")
	ErrContextLen = errors.New("slhref: context longer than 255 bytes")
	ErrRandLen    = errors.New("slhref: randomizer must be n bytes")
)

// Site names where a test can inject a fault, to check that the redundant
// computation catches it (spec §5.4, §25 item 5).
type Site int

const (
	// SiteAuthNode corrupts an XMSS authentication-path node at a layer
	// below the top: the signature still verifies, but a one-time key
	// signs a wrong root, which is what grafting forgeries need.
	SiteAuthNode Site = iota + 1
	// SiteFORSNode corrupts a FORS authentication-path node.
	SiteFORSNode
	// SiteLayerRoot corrupts an intermediate layer's root before the
	// layer above signs it.
	SiteLayerRoot
	// SiteOutput flips a bit of the finished signature.
	SiteOutput
)

// Fault injects one fault at Site (at Layer, for the layer sites), by
// flipping the lowest bit of the value's first byte. The zero value
// injects nothing.
type Fault struct {
	Site  Site
	Layer int
}

// adrs is the 32-byte address (FIPS 205 §4.2), compressed to 22 bytes
// (ADRSc) for the SHA2 hash functions (§11.2).
type adrs [32]byte

func (ad *adrs) setLayer(l uint32)        { binary.BigEndian.PutUint32(ad[0:4], l) }
func (ad *adrs) setTree(t uint64)         { clear(ad[4:8]); binary.BigEndian.PutUint64(ad[8:16], t) }
func (ad *adrs) setTypeAndClear(t uint32) { binary.BigEndian.PutUint32(ad[16:20], t); clear(ad[20:32]) }
func (ad *adrs) setKeyPair(i uint32)      { binary.BigEndian.PutUint32(ad[20:24], i) }
func (ad *adrs) keyPair() uint32          { return binary.BigEndian.Uint32(ad[20:24]) }
func (ad *adrs) setChain(i uint32)        { binary.BigEndian.PutUint32(ad[24:28], i) }
func (ad *adrs) setTreeHeight(z uint32)   { binary.BigEndian.PutUint32(ad[24:28], z) }
func (ad *adrs) setHash(i uint32)         { binary.BigEndian.PutUint32(ad[28:32], i) }
func (ad *adrs) setTreeIndex(i uint32)    { binary.BigEndian.PutUint32(ad[28:32], i) }
func (ad *adrs) treeIndex() uint32        { return binary.BigEndian.Uint32(ad[28:32]) }

// compress writes ADRSc: layer (1 byte) ‖ tree (8) ‖ type (1) ‖ the last 12.
func (ad *adrs) compress(c *[22]byte) {
	c[0] = ad[3]
	copy(c[1:9], ad[8:16])
	c[9] = ad[19]
	copy(c[10:22], ad[20:32])
}

// ctx is one signing or verification's state: the public seed's SHA-256
// midstate (PK.seed padded to a 64-byte block, which every F, H, T and PRF
// call starts with), and the fault to inject, if any.
//
// The hash each call runs in and its scratch are the ctx's own, reused
// call after call rather than allocated for each: under runtime/secret
// (the Linux build's erasing) every allocation is tracked and wiped as it
// is freed, and one per hash made a signature twelve times slower. They
// belong to this one signing alone, made under the caller's erasing, and
// wipe clears them when it's done; never shared between calls, which
// would keep one signature's secret values past its erasing.
type ctx struct {
	pkSeed []byte
	skSeed []byte
	hh     hash.Hash         // the hash every call runs in, set back to mid first
	mid    []byte            // hh's state after PK.seed ‖ 0^(64−n)
	adc    [22]byte          // the call's ADRSc
	sum    [sha256.Size]byte // the call's digest, before truncation
	sk     [N]byte           // a WOTS+ or FORS secret value, as it's used
	fault  Fault
}

func newCtx(pkSeed, skSeed []byte, f Fault) *ctx {
	hh := sha256.New()
	hh.Write(pkSeed)
	hh.Write(make([]byte, 64-N))
	mid, err := hh.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		panic(err) // sha256 always marshals
	}
	return &ctx{pkSeed: pkSeed, skSeed: skSeed, hh: hh, mid: mid, fault: f}
}

// reset sets the hash back to the midstate.
func (c *ctx) reset() {
	if err := c.hh.(encoding.BinaryUnmarshaler).UnmarshalBinary(c.mid); err != nil {
		panic(err) // its own MarshalBinary's
	}
}

// wipe clears what the calls left in the ctx: the last values hashed,
// their digest and the last secret value.
func (c *ctx) wipe() {
	c.reset()
	clear(c.adc[:])
	clear(c.sum[:])
	clear(c.sk[:])
}

// thash is F, H and T_l for SHA2 at category 1 (FIPS 205 §11.2.1):
// Trunc_n(SHA-256(PK.seed ‖ 0^(64−n) ‖ ADRSc ‖ M)), with M = x ‖ y (y
// nil for F and T_l), appended to dst. x or y may overlap dst's end: both
// are hashed before anything is appended.
func (c *ctx) thash(dst []byte, ad *adrs, x, y []byte) []byte {
	c.reset()
	ad.compress(&c.adc)
	c.hh.Write(c.adc[:])
	c.hh.Write(x)
	if y != nil {
		c.hh.Write(y)
	}
	return append(dst, c.hh.Sum(c.sum[:0])[:N]...)
}

// prf is PRF(PK.seed, SK.seed, ADRS), the same construction over SK.seed,
// into the ctx's secret value.
func (c *ctx) prf(ad *adrs) []byte { return c.thash(c.sk[:0], ad, c.skSeed, nil) }

func (c *ctx) flip(b []byte) { b[0] ^= 1 }

// base2b splits x into outLen b-bit integers, most significant first
// (FIPS 205 Algorithm 4).
func base2b(x []byte, b uint, outLen int) []uint32 {
	out := make([]uint32, outLen)
	in, bits := 0, uint(0)
	total := uint64(0)
	for i := range out {
		for bits < b {
			total = total<<8 | uint64(x[in])
			in++
			bits += 8
		}
		bits -= b
		out[i] = uint32(total>>bits) & (1<<b - 1)
	}
	return out
}

func toInt(x []byte) uint64 {
	var v uint64
	for _, b := range x {
		v = v<<8 | uint64(b)
	}
	return v
}

// chain is WOTS+'s chaining function (Algorithm 5), its result appended
// to dst, which it's worked out in.
func (c *ctx) chain(dst, x []byte, i, s uint32, ad *adrs) []byte {
	at := len(dst)
	dst = append(dst, x...)
	for j := i; j < i+s; j++ {
		ad.setHash(j)
		dst = c.thash(dst[:at], ad, dst[at:at+N], nil)
	}
	return dst
}

// wotsMsg is the message's base-w digits followed by its checksum's
// (Algorithm 7, lines 1–9).
func wotsMsg(msg []byte) []uint32 {
	digits := base2b(msg, lgw, len1)
	csum := uint32(0)
	for _, v := range digits {
		csum += w - 1 - v
	}
	csum <<= (8 - (len2*lgw)%8) % 8
	cs := []byte{byte(csum >> 8), byte(csum)}
	return append(digits, base2b(cs, lgw, len2)...)
}

func (c *ctx) wotsSKAdrs(ad *adrs) adrs {
	sk := *ad
	sk.setTypeAndClear(wotsPRF)
	sk.setKeyPair(ad.keyPair())
	return sk
}

func (c *ctx) wotsPKCompress(ad *adrs, chains []byte) []byte {
	pk := *ad
	pk.setTypeAndClear(wotsPK)
	pk.setKeyPair(ad.keyPair())
	return c.thash(nil, &pk, chains, nil)
}

// wotsPKGen is Algorithm 6.
func (c *ctx) wotsPKGen(ad *adrs) []byte {
	skAd := c.wotsSKAdrs(ad)
	tmp := make([]byte, 0, wlen*N)
	for i := uint32(0); i < wlen; i++ {
		skAd.setChain(i)
		sk := c.prf(&skAd)
		ad.setChain(i)
		tmp = c.chain(tmp, sk, 0, w-1, ad)
	}
	return c.wotsPKCompress(ad, tmp)
}

// wotsSign is Algorithm 7.
func (c *ctx) wotsSign(msg []byte, ad *adrs) []byte {
	digits := wotsMsg(msg)
	skAd := c.wotsSKAdrs(ad)
	sig := make([]byte, 0, wotsSigLen)
	for i := uint32(0); i < wlen; i++ {
		skAd.setChain(i)
		sk := c.prf(&skAd)
		ad.setChain(i)
		sig = c.chain(sig, sk, 0, digits[i], ad)
	}
	return sig
}

// wotsPKFromSig is Algorithm 8.
func (c *ctx) wotsPKFromSig(sig, msg []byte, ad *adrs) []byte {
	digits := wotsMsg(msg)
	tmp := make([]byte, 0, wlen*N)
	for i := uint32(0); i < wlen; i++ {
		ad.setChain(i)
		tmp = c.chain(tmp, sig[i*N:(i+1)*N], digits[i], w-1-digits[i], ad)
	}
	return c.wotsPKCompress(ad, tmp)
}

// xmssNode is Algorithm 9.
func (c *ctx) xmssNode(i, z uint32, ad *adrs) []byte {
	if z == 0 {
		ad.setTypeAndClear(wotsHash)
		ad.setKeyPair(i)
		return c.wotsPKGen(ad)
	}
	l := c.xmssNode(2*i, z-1, ad)
	r := c.xmssNode(2*i+1, z-1, ad)
	ad.setTypeAndClear(tree)
	ad.setTreeHeight(z)
	ad.setTreeIndex(i)
	return c.thash(l[:0], ad, l, r)
}

// xmssSign is Algorithm 10; layer only says where a fault goes.
func (c *ctx) xmssSign(msg []byte, idx uint32, ad *adrs, layer int) []byte {
	auth := make([]byte, 0, hp*N)
	for j := uint32(0); j < hp; j++ {
		node := c.xmssNode((idx>>j)^1, j, ad)
		if j == 0 && c.fault.Site == SiteAuthNode && c.fault.Layer == layer {
			c.flip(node)
		}
		auth = append(auth, node...)
	}
	ad.setTypeAndClear(wotsHash)
	ad.setKeyPair(idx)
	return append(c.wotsSign(msg, ad), auth...)
}

// xmssPKFromSig is Algorithm 11.
func (c *ctx) xmssPKFromSig(idx uint32, sig, msg []byte, ad *adrs) []byte {
	ad.setTypeAndClear(wotsHash)
	ad.setKeyPair(idx)
	node := c.wotsPKFromSig(sig[:wotsSigLen], msg, ad)
	auth := sig[wotsSigLen:]
	ad.setTypeAndClear(tree)
	ad.setTreeIndex(idx)
	for j := uint32(0); j < hp; j++ {
		ad.setTreeHeight(j + 1)
		a := auth[j*N : (j+1)*N]
		if (idx>>j)&1 == 0 {
			ad.setTreeIndex(ad.treeIndex() / 2)
			node = c.thash(node[:0], ad, node, a)
		} else {
			ad.setTreeIndex((ad.treeIndex() - 1) / 2)
			node = c.thash(node[:0], ad, a, node)
		}
	}
	return node
}

// htSign is Algorithm 12.
func (c *ctx) htSign(msg []byte, idxTree uint64, idxLeaf uint32) []byte {
	var ad adrs
	ad.setTree(idxTree)
	sigTmp := c.xmssSign(msg, idxLeaf, &ad, 0)
	sig := append(make([]byte, 0, htSigLen), sigTmp...)
	root := c.xmssPKFromSig(idxLeaf, sigTmp, msg, &ad)
	for j := 1; j < d; j++ {
		if c.fault.Site == SiteLayerRoot && c.fault.Layer == j-1 {
			c.flip(root)
		}
		idxLeaf = uint32(idxTree & (1<<hp - 1))
		idxTree >>= hp
		ad.setLayer(uint32(j))
		ad.setTree(idxTree)
		sigTmp = c.xmssSign(root, idxLeaf, &ad, j)
		sig = append(sig, sigTmp...)
		if j < d-1 {
			root = c.xmssPKFromSig(idxLeaf, sigTmp, root, &ad)
		}
	}
	return sig
}

// htVerify is Algorithm 13.
func (c *ctx) htVerify(msg, sig []byte, idxTree uint64, idxLeaf uint32, pkRoot []byte) bool {
	var ad adrs
	ad.setTree(idxTree)
	node := c.xmssPKFromSig(idxLeaf, sig[:xmssSigLen], msg, &ad)
	for j := 1; j < d; j++ {
		idxLeaf = uint32(idxTree & (1<<hp - 1))
		idxTree >>= hp
		ad.setLayer(uint32(j))
		ad.setTree(idxTree)
		node = c.xmssPKFromSig(idxLeaf, sig[j*xmssSigLen:(j+1)*xmssSigLen], node, &ad)
	}
	return hmac.Equal(node, pkRoot)
}

// forsSK is Algorithm 14, into the ctx's secret value.
func (c *ctx) forsSK(ad *adrs, idx uint32) []byte {
	sk := *ad
	sk.setTypeAndClear(forsPRF)
	sk.setKeyPair(ad.keyPair())
	sk.setTreeIndex(idx)
	return c.prf(&sk)
}

// forsNode is Algorithm 15.
func (c *ctx) forsNode(i, z uint32, ad *adrs) []byte {
	if z == 0 {
		sk := c.forsSK(ad, i)
		ad.setTreeHeight(0)
		ad.setTreeIndex(i)
		return c.thash(nil, ad, sk, nil)
	}
	l := c.forsNode(2*i, z-1, ad)
	r := c.forsNode(2*i+1, z-1, ad)
	ad.setTreeHeight(z)
	ad.setTreeIndex(i)
	return c.thash(l[:0], ad, l, r)
}

// forsSign is Algorithm 16.
func (c *ctx) forsSign(md []byte, ad *adrs) []byte {
	indices := base2b(md, a, k)
	sig := make([]byte, 0, forsSigLen)
	for i := uint32(0); i < k; i++ {
		sig = append(sig, c.forsSK(ad, i<<a+indices[i])...)
		for j := uint32(0); j < a; j++ {
			s := (indices[i] >> j) ^ 1
			node := c.forsNode(i<<(a-j)+s, j, ad)
			if i == 0 && j == 0 && c.fault.Site == SiteFORSNode {
				c.flip(node)
			}
			sig = append(sig, node...)
		}
	}
	return sig
}

// forsPKFromSig is Algorithm 17.
func (c *ctx) forsPKFromSig(sig, md []byte, ad *adrs) []byte {
	indices := base2b(md, a, k)
	roots := make([]byte, 0, k*N)
	for i := uint32(0); i < k; i++ {
		part := sig[i*(a+1)*N : (i+1)*(a+1)*N]
		ad.setTreeHeight(0)
		ad.setTreeIndex(i<<a + indices[i])
		node := c.thash(nil, ad, part[:N], nil)
		auth := part[N:]
		for j := uint32(0); j < a; j++ {
			ad.setTreeHeight(j + 1)
			an := auth[j*N : (j+1)*N]
			if (indices[i]>>j)&1 == 0 {
				ad.setTreeIndex(ad.treeIndex() / 2)
				node = c.thash(node[:0], ad, node, an)
			} else {
				ad.setTreeIndex((ad.treeIndex() - 1) / 2)
				node = c.thash(node[:0], ad, an, node)
			}
		}
		roots = append(roots, node...)
	}
	pk := *ad
	pk.setTypeAndClear(forsRoots)
	pk.setKeyPair(ad.keyPair())
	return c.thash(nil, &pk, roots, nil)
}

// hMsg is H_msg for SHA2 at category 1:
// MGF1-SHA-256(R ‖ PK.seed ‖ SHA-256(R ‖ PK.seed ‖ PK.root ‖ M), m).
func hMsg(r, pkSeed, pkRoot, msg []byte) []byte {
	inner := sha256.New()
	inner.Write(r)
	inner.Write(pkSeed)
	inner.Write(pkRoot)
	inner.Write(msg)
	seed := append(append(append([]byte(nil), r...), pkSeed...), inner.Sum(nil)...)
	out := make([]byte, 0, m+sha256.Size)
	for ctr := uint32(0); len(out) < m; ctr++ {
		hh := sha256.New()
		hh.Write(seed)
		hh.Write(binary.BigEndian.AppendUint32(nil, ctr))
		out = hh.Sum(out)
	}
	return out[:m]
}

// prfMsg is PRF_msg: Trunc_n(HMAC-SHA-256(SK.prf, opt_rand ‖ M)).
func prfMsg(skPrf, optRand, msg []byte) []byte {
	mac := hmac.New(sha256.New, skPrf)
	mac.Write(optRand)
	mac.Write(msg)
	return mac.Sum(nil)[:N]
}

// splitDigest takes md, idx_tree and idx_leaf from H_msg's output
// (Algorithm 19, lines 6–10).
func splitDigest(digest []byte) (md []byte, idxTree uint64, idxLeaf uint32) {
	md = digest[:mdLen]
	idxTree = toInt(digest[mdLen:mdLen+treeIdxLen]) & (1<<(h-hp) - 1)
	idxLeaf = uint32(toInt(digest[mdLen+treeIdxLen:mdLen+treeIdxLen+leafIdxLen]) & (1<<hp - 1))
	return
}

// KeyGen is slh_keygen_internal (Algorithm 18): the 64-byte private key
// SK.seed ‖ SK.prf ‖ PK.seed ‖ PK.root and the 32-byte public key
// PK.seed ‖ PK.root.
func KeyGen(skSeed, skPrf, pkSeed []byte) (priv, pub []byte, err error) {
	if len(skSeed) != N || len(skPrf) != N || len(pkSeed) != N {
		return nil, nil, ErrKeyLen
	}
	c := newCtx(pkSeed, skSeed, Fault{})
	defer c.wipe()
	var ad adrs
	ad.setLayer(d - 1)
	root := c.xmssNode(0, hp, &ad)
	priv = make([]byte, 0, PrivateKeyLen)
	priv = append(append(append(append(priv, skSeed...), skPrf...), pkSeed...), root...)
	pub = append(append(make([]byte, 0, PublicKeyLen), pkSeed...), root...)
	return priv, pub, nil
}

// SignInternal is slh_sign_internal (Algorithm 19) over an already
// formatted message M', with randomizer addRand (PK.seed for the
// deterministic variant).
func SignInternal(priv, msg, addRand []byte) ([]byte, error) {
	return signInternal(priv, msg, addRand, Fault{})
}

func signInternal(priv, msg, addRand []byte, f Fault) ([]byte, error) {
	if len(priv) != PrivateKeyLen {
		return nil, ErrKeyLen
	}
	if len(addRand) != N {
		return nil, ErrRandLen
	}
	skSeed, skPrf, pkSeed, pkRoot := priv[:N], priv[N:2*N], priv[2*N:3*N], priv[3*N:]
	c := newCtx(pkSeed, skSeed, f)
	defer c.wipe()
	r := prfMsg(skPrf, addRand, msg)
	md, idxTree, idxLeaf := splitDigest(hMsg(r, pkSeed, pkRoot, msg))
	var ad adrs
	ad.setTree(idxTree)
	ad.setTypeAndClear(forsTree)
	ad.setKeyPair(idxLeaf)
	forsSig := c.forsSign(md, &ad)
	forsPK := c.forsPKFromSig(forsSig, md, &ad)
	sig := make([]byte, 0, SignatureLen)
	sig = append(append(append(sig, r...), forsSig...), c.htSign(forsPK, idxTree, idxLeaf)...)
	if f.Site == SiteOutput {
		sig[len(sig)/2] ^= 1
	}
	return sig, nil
}

// VerifyInternal is slh_verify_internal (Algorithm 20) over M'.
func VerifyInternal(pub, msg, sig []byte) bool {
	if len(pub) != PublicKeyLen || len(sig) != SignatureLen {
		return false
	}
	pkSeed, pkRoot := pub[:N], pub[N:]
	c := newCtx(pkSeed, nil, Fault{})
	r := sig[:N]
	forsSig := sig[N : N+forsSigLen]
	htSig := sig[N+forsSigLen:]
	md, idxTree, idxLeaf := splitDigest(hMsg(r, pkSeed, pkRoot, msg))
	var ad adrs
	ad.setTree(idxTree)
	ad.setTypeAndClear(forsTree)
	ad.setKeyPair(idxLeaf)
	forsPK := c.forsPKFromSig(forsSig, md, &ad)
	return c.htVerify(forsPK, htSig, idxTree, idxLeaf, pkRoot)
}

// PureMessage is M' for pure SLH-DSA with a context (Algorithms 22, 24):
// 0x00 ‖ len(ctx) ‖ ctx ‖ M.
func PureMessage(msg, context []byte) ([]byte, error) {
	if len(context) > 255 {
		return nil, ErrContextLen
	}
	out := make([]byte, 0, 2+len(context)+len(msg))
	out = append(out, 0, byte(len(context)))
	out = append(out, context...)
	return append(out, msg...), nil
}

// Sign is pure, hedged slh_sign (Algorithm 22) with the given randomizer.
func Sign(priv, msg, context, addRand []byte) ([]byte, error) {
	return SignFaulty(priv, msg, context, addRand, Fault{})
}

// SignFaulty is Sign with a fault injected, for testing that the
// redundant computation catches faults. It must never be used to produce
// a signature that leaves the process.
func SignFaulty(priv, msg, context, addRand []byte, f Fault) ([]byte, error) {
	mp, err := PureMessage(msg, context)
	if err != nil {
		return nil, err
	}
	return signInternal(priv, mp, addRand, f)
}

// Verify is pure slh_verify (Algorithm 24).
func Verify(pub, msg, sig, context []byte) bool {
	mp, err := PureMessage(msg, context)
	if err != nil {
		return false
	}
	return VerifyInternal(pub, mp, sig)
}
