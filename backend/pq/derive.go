// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

// Package pq holds the quantum-safe account's pure parts: key derivation,
// signing with fault checks, the intent's EIP-712 encoding, its ABI, gas
// and fee rules (PQ-ACCOUNT-SPEC.md). Nothing here knows of the wallet, so
// the reference relayer and the offline signer use the same code.
package pq

import (
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/wallet"
	"github.com/btcsuite/btcd/btcutil/hdkeychain"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/tyler-smith/go-bip39"
)

// Chains with their own keys (spec §6.2). Every other chain shares the
// "other" network's SLH-DSA keys and ECDSA account, never mainnet's.
const (
	MainnetChainID uint64 = 2110
	TestnetChainID uint64 = 2111
)

// Index bounds (spec §6.2, §15). The wallet refuses to derive outside
// them, so 1000·x + g is unique and the ERC-8499 account packing has its
// bits 20–28 clear.
const (
	MaxAccounts    = 1000    // i and r: 0 ≤ x < 1000
	MaxGenerations = 1000    // g: 0 ≤ g < 1000
	MaxChildIndex  = 1 << 31 // j and k: hardened BIP-32 children
)

// KeyTypeSLHDSA128s is the ERC-8499 key type of the version 1 scheme, the
// FIPS 205 parameter set's name (spec §6.2, §7.5).
const KeyTypeSLHDSA128s = "SLH-DSA-SHA2-128s"

// erc8499Salt is ERC-8499's HKDF-Extract salt, pinned to commit e4f5340.
const erc8499Salt = "HBKD/v1"

// erc8499Stateless is ERC-8499's purpose byte for stateless keys.
const erc8499Stateless = 0x01

// slhSeedLen is SK.seed ‖ SK.prf ‖ PK.seed for n = 16.
const slhSeedLen = 48

// Branch is who an account's keys belong to: the owner's own accounts
// (x = i), or accounts received from someone else (x = r, a later version;
// restore already searches it).
type Branch uint8

const (
	Own      Branch = 0
	Received Branch = 1
)

var (
	ErrIndexRange    = errors.New("pq: key index out of range")
	ErrChainID       = errors.New("pq: chain ID can't be used in a hardened path")
	ErrSeedLen       = errors.New("pq: a BIP-39 seed is 64 bytes")
	ErrBadMnemonic   = errors.New("pq: not a valid recovery phrase")
	ErrShortRead     = errors.New("pq: key material ran out")
	ErrNilReader     = errors.New("pq: no key material to read")
	ErrUnknownBranch = errors.New("pq: unknown key branch")
)

// network is ERC-8499's 2-bit network field: 0 mainnet, 1 testnet, 2 any
// other chain (3 reserved).
func network(chainID uint64) uint32 {
	switch chainID {
	case MainnetChainID:
		return 0
	case TestnetChainID:
		return 1
	default:
		return 2
	}
}

// ecdsaAccount is the ECDSA leg's BIP-44 account A: 100 on mainnet, 99 on
// testnet, 98 elsewhere, inside Trezor's 0–100 range (spec §6.2).
func ecdsaAccount(chainID uint64) uint32 {
	return 100 - network(chainID)
}

func checkBranch(b Branch) error {
	if b != Own && b != Received {
		return ErrUnknownBranch
	}
	return nil
}

func checkAccount(x, g uint32) error {
	if x >= MaxAccounts || g >= MaxGenerations {
		return fmt.Errorf("%w: account %d, generation %d", ErrIndexRange, x, g)
	}
	return nil
}

// AccountNumber is ERC-8499's account field for a key:
// net·2^30 + b·2^29 + g·2^10 + x (spec §6.2).
func AccountNumber(chainID uint64, b Branch, x, g uint32) (uint32, error) {
	if err := checkBranch(b); err != nil {
		return 0, err
	}
	if err := checkAccount(x, g); err != nil {
		return 0, err
	}
	return network(chainID)<<30 | uint32(b)<<29 | g<<10 | x, nil
}

// SeedFromMnemonic is the 64-byte BIP-39 seed of a phrase, refusing one
// that fails the wordlist or checksum (ERC-8499 requires both). The
// passphrase must already be NFKD-normalised, as the wallet's are. The
// caller clears the result.
func SeedFromMnemonic(mnemonic, passphrase string) ([]byte, error) {
	seed, err := bip39.NewSeedWithErrorChecking(mnemonic, passphrase)
	if err != nil {
		return nil, ErrBadMnemonic
	}
	return seed, nil
}

// slhInfo is ERC-8499's HKDF info for an SLH-DSA-SHA2-128s key:
// 0x01 ‖ be32(account) ‖ be16(48) ‖ len(keyType) ‖ keyType, 25 bytes.
func slhInfo(account uint32) []byte {
	info := make([]byte, 0, 8+len(KeyTypeSLHDSA128s))
	info = append(info, erc8499Stateless)
	info = binary.BigEndian.AppendUint32(info, account)
	info = binary.BigEndian.AppendUint16(info, slhSeedLen)
	info = append(info, byte(len(KeyTypeSLHDSA128s)))
	return append(info, KeyTypeSLHDSA128s...)
}

// SLHSeed is the 48 bytes SK.seed ‖ SK.prf ‖ PK.seed of the SLH-DSA key
// for (chain, branch, x, g), from a BIP-39 seed by ERC-8499 (spec §6.2).
// The caller clears the result.
func SLHSeed(seed []byte, chainID uint64, b Branch, x, g uint32) ([]byte, error) {
	if len(seed) != 64 {
		return nil, ErrSeedLen
	}
	account, err := AccountNumber(chainID, b, x, g)
	if err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha512.New, seed, []byte(erc8499Salt))
	if err != nil {
		return nil, err
	}
	defer clear(prk)
	return hkdf.Expand(sha512.New, prk, string(slhInfo(account)), slhSeedLen)
}

// fullReader hands out key material in order, with io.ReadFull's
// semantics in every Read: all the bytes asked for, or an error, never a
// short count. circl's GenerateKey makes three Reads and ignores the count
// (spec §6.2), so a short read would silently give a different key.
type fullReader struct {
	buf []byte
}

// NewKeyReader reads the bytes of an SLHSeed, for circl's GenerateKey. It
// refuses to exist without them: circl turns a nil reader into crypto/rand,
// a key no restore could reproduce.
func NewKeyReader(material []byte) (io.Reader, error) {
	if len(material) == 0 {
		return nil, ErrNilReader
	}
	return &fullReader{buf: material}, nil
}

func (r *fullReader) Read(p []byte) (int, error) {
	if len(p) > len(r.buf) {
		return 0, ErrShortRead
	}
	n := copy(p, r.buf)
	r.buf = r.buf[n:]
	return n, nil
}

// Fingerprint is ERC-8499's fingerprint of a phrase: the first 4 bytes of
// SHA-256 of its account-0 public key, as 8 hex digits. It is computed
// from the public key only, never from a seed (spec §6.2).
func Fingerprint(accountZeroPK []byte) string {
	sum := sha256.Sum256(accountZeroPK)
	return hex.EncodeToString(sum[:4])
}

const hardened = hdkeychain.HardenedKeyStart

func hardenedChain(chainID uint64) (uint32, error) {
	if chainID == 0 || chainID >= hardened {
		return 0, ErrChainID
	}
	return uint32(chainID) + hardened, nil
}

// ECDSALegPath is the ECDSA leg's path: m/44'/60'/A'/0/(1000·i + g) for
// the owner's accounts, m/44'/60'/A'/1/(1000·r + g) for received ones.
// The last two levels stay unhardened so Trezor's Strict safety checks
// accept them (spec §6.2).
func ECDSALegPath(chainID uint64, b Branch, x, g uint32) (wallet.DerivationPath, error) {
	if err := checkBranch(b); err != nil {
		return nil, err
	}
	if err := checkAccount(x, g); err != nil {
		return nil, err
	}
	return wallet.DerivationPath{
		44 + hardened, 60 + hardened, ecdsaAccount(chainID) + hardened,
		uint32(b), 1000*x + g,
	}, nil
}

// GasKeyPath is the gas key's path: m/44'/60'/C'/1'/i' for the owner's
// accounts, m/44'/60'/C'/3'/r' for received ones.
func GasKeyPath(chainID uint64, b Branch, x uint32) (wallet.DerivationPath, error) {
	if err := checkBranch(b); err != nil {
		return nil, err
	}
	if err := checkAccount(x, 0); err != nil {
		return nil, err
	}
	c, err := hardenedChain(chainID)
	if err != nil {
		return nil, err
	}
	return wallet.DerivationPath{44 + hardened, 60 + hardened, c, 1 + 2*uint32(b) + hardened, x + hardened}, nil
}

// DepositBranchPath is the parent of an account's deposit addresses,
// m/44'/60'/C'/2'/i' (received: 4'/r'). Its extended private key is what
// an offline-signed account exports to the online wallet (spec §10.3).
func DepositBranchPath(chainID uint64, b Branch, x uint32) (wallet.DerivationPath, error) {
	if err := checkBranch(b); err != nil {
		return nil, err
	}
	if err := checkAccount(x, 0); err != nil {
		return nil, err
	}
	c, err := hardenedChain(chainID)
	if err != nil {
		return nil, err
	}
	return wallet.DerivationPath{44 + hardened, 60 + hardened, c, 2 + 2*uint32(b) + hardened, x + hardened}, nil
}

// DepositPath is deposit address j's path: m/44'/60'/C'/2'/i'/j'
// (received: 4'/r'/j').
func DepositPath(chainID uint64, b Branch, x, j uint32) (wallet.DerivationPath, error) {
	if j >= MaxChildIndex {
		return nil, fmt.Errorf("%w: deposit %d", ErrIndexRange, j)
	}
	p, err := DepositBranchPath(chainID, b, x)
	if err != nil {
		return nil, err
	}
	return append(p, j+hardened), nil
}

// OutboxPath is exchange outbox k's path: m/44'/60'/C'/5'/i'/k'
// (spec §8.10).
func OutboxPath(chainID uint64, i, k uint32) (wallet.DerivationPath, error) {
	if err := checkAccount(i, 0); err != nil {
		return nil, err
	}
	if k >= MaxChildIndex {
		return nil, fmt.Errorf("%w: outbox %d", ErrIndexRange, k)
	}
	c, err := hardenedChain(chainID)
	if err != nil {
		return nil, err
	}
	return wallet.DerivationPath{44 + hardened, 60 + hardened, c, 5 + hardened, i + hardened, k + hardened}, nil
}

// DeriveECDSA derives the secp256k1 key at a BIP-32 path from a 64-byte
// BIP-39 seed, clearing every intermediate secret. The caller clears the
// key (ZeroKey).
func DeriveECDSA(seed []byte, path wallet.DerivationPath) (*ecdsa.PrivateKey, error) {
	if len(seed) != 64 {
		return nil, ErrSeedLen
	}
	key, err := hdkeychain.NewMaster(seed, &chaincfg.MainNetParams)
	if err != nil {
		return nil, err
	}
	for _, step := range path {
		child, err := key.Derive(step)
		key.Zero()
		if err != nil {
			return nil, err
		}
		key = child
	}
	defer key.Zero()
	ec, err := key.ECPrivKey()
	if err != nil {
		return nil, err
	}
	raw := ec.Serialize()
	defer clear(raw)
	ec.Zero()
	return crypto.ToECDSA(raw)
}

// ZeroKey clears a private key's scalar, as far as Go allows.
func ZeroKey(k *ecdsa.PrivateKey) {
	if k == nil || k.D == nil {
		return
	}
	clear(k.D.Bits())
}
