// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"encoding/hex"
	"errors"
	"strings"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/wallet"
	"github.com/cloudflare/circl/sign/slhdsa"
)

// The spec's known-answer mnemonic: "abandon" ×23, "art"; empty passphrase.
var katMnemonic = strings.Repeat("abandon ", 23) + "art"

func katSeed(t *testing.T) []byte {
	t.Helper()
	s, err := SeedFromMnemonic(katMnemonic, "")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func mustHex(t testing.TB, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestSLHSeedVectors pins spec §6.2's table: a library or code change can
// never silently move users' addresses.
func TestSLHSeedVectors(t *testing.T) {
	seed := katSeed(t)
	cases := []struct {
		name    string
		chain   uint64
		b       Branch
		x, g    uint32
		account uint32
		okm     string
	}{
		{"mainnet i=0 g=0", MainnetChainID, Own, 0, 0, 0x00000000, "9a4f5ec07d81f8f9b5ad67afe96d81793158212491f532a49a3139ac24e971059feb56347e8b95e5c18e1879d3ecf3bd"},
		{"mainnet i=1 g=0", MainnetChainID, Own, 1, 0, 0x00000001, "252366c24966e7ff3198cff051982545c586d32d1c27d78064fc47b6cd26ec7848f27d83a8b4af172b8dfe9afdc82acd"},
		{"mainnet i=0 g=1", MainnetChainID, Own, 0, 1, 0x00000400, "e2197b31569dfb07bee5dd134bcc1ae135fbff1b700e7fb5e4d7e3b89a4109b944ef94d0105a9a484edfd352e1e30e3d"},
		{"mainnet i=999 g=999", MainnetChainID, Own, 999, 999, 0x000f9fe7, "5862883b5e107a72d832a36cca25158a5c3e039c3df4412bc177d2e96800e205f9f050a88783fb92c8cb7dc5ce438550"},
		{"testnet i=0 g=0", TestnetChainID, Own, 0, 0, 0x40000000, "bd0baf12fa167e13d0a97de27063578be186461568fbeec389c192113a882cee9be6974a0e2c71647ed9cc707f0d01b4"},
		{"other i=0 g=0", 1337, Own, 0, 0, 0x80000000, "d2e0dfe812e538ed4a457d0499191bd26e200ecb10f112e1dec28c9b92a2ad73528a3dfc739e46598021daa616faa55a"},
		{"received r=0 g=0", MainnetChainID, Received, 0, 0, 0x20000000, "339a49ec2e4512231336a8c73c986a91781f3b3830336fe3d3153294776d5ecaa42e0e473cf523d31afca2a66873fd29"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			acct, err := AccountNumber(c.chain, c.b, c.x, c.g)
			if err != nil {
				t.Fatal(err)
			}
			if acct != c.account {
				t.Fatalf("account = %#08x, want %#08x", acct, c.account)
			}
			okm, err := SLHSeed(seed, c.chain, c.b, c.x, c.g)
			if err != nil {
				t.Fatal(err)
			}
			if got := hex.EncodeToString(okm); got != c.okm {
				t.Fatalf("seed = %s\n want %s", got, c.okm)
			}
		})
	}
}

// TestERC8499PublicKey: the mainnet i=0, g=0 key is ERC-8499's account-0
// key, whose public key the ERC publishes.
func TestERC8499PublicKey(t *testing.T) {
	okm, err := SLHSeed(katSeed(t), MainnetChainID, Own, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewKeyReader(okm)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, err := slhdsa.GenerateKey(r, slhdsa.SHA2_128s)
	if err != nil {
		t.Fatal(err)
	}
	pk, _ := pub.MarshalBinary()
	want := "9feb56347e8b95e5c18e1879d3ecf3bd8aa1a5ce8e63e5240b7521b3648b8298"
	if hex.EncodeToString(pk) != want {
		t.Fatalf("pk = %x, want %s", pk, want)
	}
	if fp := Fingerprint(pk); len(fp) != 8 {
		t.Fatalf("fingerprint %q isn't 8 hex digits", fp)
	}
}

func TestSLHInfoLayout(t *testing.T) {
	info := slhInfo(0x000f9fe7)
	want := append(mustHex(t, "01000f9fe7003011"), "SLH-DSA-SHA2-128s"...)
	if !bytes.Equal(info, want) || len(info) != 25 {
		t.Fatalf("info = %x (%d bytes), want %x", info, len(info), want)
	}
}

func TestIndexBounds(t *testing.T) {
	seed := katSeed(t)
	for _, c := range []struct {
		x, g uint32
		ok   bool
	}{
		{0, 0, true}, {999, 999, true}, {1000, 0, false}, {0, 1000, false},
		{^uint32(0), 0, false}, {0, ^uint32(0), false},
	} {
		_, err := SLHSeed(seed, MainnetChainID, Own, c.x, c.g)
		if (err == nil) != c.ok {
			t.Errorf("SLHSeed(x=%d, g=%d) err = %v, want ok=%v", c.x, c.g, err, c.ok)
		}
		if !c.ok && !errors.Is(err, ErrIndexRange) {
			t.Errorf("SLHSeed(x=%d, g=%d) err = %v, want ErrIndexRange", c.x, c.g, err)
		}
		_, err = ECDSALegPath(MainnetChainID, Own, c.x, c.g)
		if (err == nil) != c.ok {
			t.Errorf("ECDSALegPath(x=%d, g=%d) err = %v, want ok=%v", c.x, c.g, err, c.ok)
		}
	}
	if _, err := AccountNumber(MainnetChainID, Branch(2), 0, 0); !errors.Is(err, ErrUnknownBranch) {
		t.Fatalf("branch 2: %v", err)
	}
	if _, err := DepositPath(MainnetChainID, Own, 0, MaxChildIndex); !errors.Is(err, ErrIndexRange) {
		t.Fatalf("deposit 2^31: %v", err)
	}
	if _, err := DepositPath(MainnetChainID, Own, 0, MaxChildIndex-1); err != nil {
		t.Fatalf("deposit 2^31-1: %v", err)
	}
	if _, err := OutboxPath(MainnetChainID, 0, MaxChildIndex); !errors.Is(err, ErrIndexRange) {
		t.Fatalf("outbox 2^31: %v", err)
	}
	if _, err := GasKeyPath(1<<31, Own, 0); !errors.Is(err, ErrChainID) {
		t.Fatalf("chain 2^31: %v", err)
	}
	if _, err := GasKeyPath(0, Own, 0); !errors.Is(err, ErrChainID) {
		t.Fatalf("chain 0: %v", err)
	}
}

// TestAccountPackingUnique: no two (net, b, g, x) in range share an account
// number, and bits 20–28 stay clear.
func TestAccountPackingUnique(t *testing.T) {
	seen := make(map[uint32]struct{}, 2*3*MaxGenerations*MaxAccounts/50)
	for _, chain := range []uint64{MainnetChainID, TestnetChainID, 5} {
		for _, b := range []Branch{Own, Received} {
			for g := uint32(0); g < MaxGenerations; g += 37 {
				for x := uint32(0); x < MaxAccounts; x += 7 {
					a, err := AccountNumber(chain, b, x, g)
					if err != nil {
						t.Fatal(err)
					}
					if a&0x1ff00000 != 0 {
						t.Fatalf("account %#x uses bits 20–28", a)
					}
					if _, dup := seen[a]; dup {
						t.Fatalf("duplicate account %#x", a)
					}
					seen[a] = struct{}{}
				}
			}
		}
	}
}

func TestKeyReader(t *testing.T) {
	if _, err := NewKeyReader(nil); !errors.Is(err, ErrNilReader) {
		t.Fatalf("nil material: %v", err)
	}
	r, _ := NewKeyReader(make([]byte, 40))
	if _, _, err := slhdsa.GenerateKey(r, slhdsa.SHA2_128s); !errors.Is(err, ErrShortRead) {
		t.Fatalf("40 bytes for a 48-byte key: %v", err)
	}
	r, _ = NewKeyReader([]byte{1, 2, 3})
	buf := make([]byte, 4)
	if n, err := r.Read(buf); n != 0 || !errors.Is(err, ErrShortRead) {
		t.Fatalf("short Read = %d, %v; want 0, ErrShortRead", n, err)
	}
	if n, err := r.Read(buf[:3]); n != 3 || err != nil {
		t.Fatalf("exact Read = %d, %v", n, err)
	}
}

func TestBadMnemonic(t *testing.T) {
	for _, m := range []string{
		strings.Repeat("abandon ", 24),           // bad checksum
		strings.Repeat("abandon ", 23) + "zzzzz", // not in the wordlist
		"",
	} {
		if _, err := SeedFromMnemonic(strings.TrimSpace(m), ""); !errors.Is(err, ErrBadMnemonic) {
			t.Errorf("%q: %v", m, err)
		}
	}
	if _, err := SLHSeed(make([]byte, 32), MainnetChainID, Own, 0, 0); !errors.Is(err, ErrSeedLen) {
		t.Fatalf("32-byte seed: %v", err)
	}
}

func TestPaths(t *testing.T) {
	cases := []struct {
		name string
		get  func() (wallet.DerivationPath, error)
		want string
	}{
		{"leg mainnet", func() (wallet.DerivationPath, error) { return ECDSALegPath(MainnetChainID, Own, 3, 2) }, "m/44'/60'/100'/0/3002"},
		{"leg testnet", func() (wallet.DerivationPath, error) { return ECDSALegPath(TestnetChainID, Own, 0, 0) }, "m/44'/60'/99'/0/0"},
		{"leg other", func() (wallet.DerivationPath, error) { return ECDSALegPath(1337, Own, 999, 999) }, "m/44'/60'/98'/0/999999"},
		{"leg received", func() (wallet.DerivationPath, error) { return ECDSALegPath(MainnetChainID, Received, 4, 1) }, "m/44'/60'/100'/1/4001"},
		{"gas", func() (wallet.DerivationPath, error) { return GasKeyPath(MainnetChainID, Own, 7) }, "m/44'/60'/2110'/1'/7'"},
		{"gas received", func() (wallet.DerivationPath, error) { return GasKeyPath(MainnetChainID, Received, 7) }, "m/44'/60'/2110'/3'/7'"},
		{"deposit", func() (wallet.DerivationPath, error) { return DepositPath(TestnetChainID, Own, 1, 5) }, "m/44'/60'/2111'/2'/1'/5'"},
		{"deposit received", func() (wallet.DerivationPath, error) { return DepositPath(TestnetChainID, Received, 1, 5) }, "m/44'/60'/2111'/4'/1'/5'"},
		{"deposit branch", func() (wallet.DerivationPath, error) { return DepositBranchPath(MainnetChainID, Own, 2) }, "m/44'/60'/2110'/2'/2'"},
		{"outbox", func() (wallet.DerivationPath, error) { return OutboxPath(MainnetChainID, 0, 9) }, "m/44'/60'/2110'/5'/0'/9'"},
	}
	for _, c := range cases {
		p, err := c.get()
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if p.String() != c.want {
			t.Errorf("%s = %s, want %s", c.name, p, c.want)
		}
	}
}

// TestBranchesDisjoint: a received account's keys never equal one of the
// owner's own at the same index (spec §6.2), on every leg.
func TestBranchesDisjoint(t *testing.T) {
	seed := katSeed(t)
	own, _ := SLHSeed(seed, MainnetChainID, Own, 0, 0)
	rec, _ := SLHSeed(seed, MainnetChainID, Received, 0, 0)
	if bytes.Equal(own, rec) {
		t.Fatal("SLH-DSA seeds coincide")
	}
	addr := func(p wallet.DerivationPath, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		k, err := DeriveECDSA(seed, p)
		if err != nil {
			t.Fatal(err)
		}
		defer ZeroKey(k)
		return crypto.PubkeyToAddress(k.PublicKey).Hex()
	}
	seen := map[string]string{}
	for name, a := range map[string]string{
		"leg own":       addr(ECDSALegPath(MainnetChainID, Own, 0, 0)),
		"leg received":  addr(ECDSALegPath(MainnetChainID, Received, 0, 0)),
		"gas own":       addr(GasKeyPath(MainnetChainID, Own, 0)),
		"gas received":  addr(GasKeyPath(MainnetChainID, Received, 0)),
		"dep own":       addr(DepositPath(MainnetChainID, Own, 0, 0)),
		"dep received":  addr(DepositPath(MainnetChainID, Received, 0, 0)),
		"outbox":        addr(OutboxPath(MainnetChainID, 0, 0)),
		"leg testnet":   addr(ECDSALegPath(TestnetChainID, Own, 0, 0)),
		"gas testnet":   addr(GasKeyPath(TestnetChainID, Own, 0)),
		"leg other":     addr(ECDSALegPath(1337, Own, 0, 0)),
		"leg gen 1":     addr(ECDSALegPath(MainnetChainID, Own, 0, 1)),
		"leg account 1": addr(ECDSALegPath(MainnetChainID, Own, 1, 0)),
	} {
		if other, dup := seen[a]; dup {
			t.Fatalf("%s and %s share address %s", name, other, a)
		}
		seen[a] = name
	}
}

// TestECDSAMatchesMetaMask: DeriveECDSA is plain BIP-32, the key at
// m/44'/60'/0'/0/0 of the standard test phrase is the one every wallet
// derives.
func TestECDSAMatchesMetaMask(t *testing.T) {
	seed, err := SeedFromMnemonic("test test test test test test test test test test test junk", "")
	if err != nil {
		t.Fatal(err)
	}
	k, err := DeriveECDSA(seed, wallet.DerivationPath{44 + hardened, 60 + hardened, hardened, 0, 0})
	if err != nil {
		t.Fatal(err)
	}
	defer ZeroKey(k)
	if a := crypto.PubkeyToAddress(k.PublicKey).Hex(); a != "0xf39Fd6e51aad88F6F4ce6aB8827279cffFb92266" {
		t.Fatalf("address = %s", a)
	}
}
