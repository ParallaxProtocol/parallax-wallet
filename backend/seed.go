// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"crypto/ecdsa"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/wallet"
	"github.com/ParallaxProtocol/parallax/v2/wallet/keystore"
	"github.com/btcsuite/btcd/btcutil/hdkeychain"
	"github.com/btcsuite/btcd/chaincfg"
	"github.com/tyler-smith/go-bip39"
	"golang.org/x/text/unicode/norm"
)

// Recovery phrases: BIP-39 mnemonics, each with an optional BIP-39
// passphrase, from which accounts are derived along the paths wallets use
// (BIP-32, BIP-44), so the same words (and passphrase) restore the same
// accounts here, in MetaMask and in hardware wallets. Nothing here is new
// cryptography: the words and their checksum are go-bip39's, the
// derivation btcd's hdkeychain, and the encryption the daemon's keystore.
//
// A wallet may hold several phrases. Each is kept in the vault (vault.go),
// its entropy and passphrase encrypted with the wallet password; each
// account derived from one goes into the keystore under the same password,
// so sending and the other account actions don't touch the phrase. A
// phrase is decrypted only to derive accounts or to show it to its owner,
// and the decrypted bytes are cleared after use. (The words pass through
// Go strings, which can't be cleared; they are dropped as soon as the call
// returns.)

var (
	ErrSeedExists     = errors.New("wallet: this recovery phrase is already in the wallet")
	ErrBadMnemonic    = errors.New("wallet: not a valid recovery phrase")
	ErrLongPassphrase = errors.New("wallet: the passphrase is too long")
	// ErrAccountsInWallet: every account picked is in the wallet already
	ErrAccountsInWallet = errors.New("wallet: the accounts picked are already in the wallet")
	// ErrPQLegPath: a Ledger Live account picked is at the path of a
	// quantum-safe account's ECDSA leg (pqLegPath)
	ErrPQLegPath = errors.New("wallet: Ledger Live accounts 98 to 100 are kept for the second key of quantum-safe accounts")
)

const (
	// seedEntropyBits makes a 12-word phrase, as MetaMask does: 128 bits.
	seedEntropyBits = 128
	maxPassphrase   = 1024
)

// Derivation schemes: the paths wallets commonly put accounts at under a
// phrase. Standard is MetaMask's (and Trezor's, and most wallets'); the
// others let a phrase from a Ledger restore what Ledger Live or its older
// apps made from it. The daemon's wallet package defines their bases.
const (
	SchemeStandard   = "standard"   // m/44'/60'/0'/0/n
	SchemeLedgerLive = "ledgerlive" // m/44'/60'/n'/0/0
	SchemeLegacy     = "legacy"     // m/44'/60'/0'/n
)

// maxScan bounds one scan, and maxSeedIndex how deep a scan may go.
const (
	maxScan      = 20
	maxSeedIndex = 1000
)

// SeedInfo is one recovery phrase as the frontend shows it: nothing
// secret.
type SeedInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Confirmed     bool   `json:"confirmed"`
	HasPassphrase bool   `json:"hasPassphrase"`
	Accounts      int    `json:"accounts"`
	// QuantumSafe: the phrase owns quantum-safe accounts (pqstore.go)
	QuantumSafe bool `json:"quantumSafe"`
	// MadeHere: a new owner phrase the quantum-safe create flow made here
	// (seedMeta.MadeHere): no copy of it was typed anywhere else
	MadeHere bool `json:"madeHere"`
}

// SeedPhrase is a phrase made or shown for its owner: its words, its
// passphrase if it has one, and the account made with it, if any.
type SeedPhrase struct {
	SeedID     string        `json:"seedId"`
	Words      []string      `json:"words"`
	Passphrase string        `json:"passphrase"`
	Account    WalletAccount `json:"account"`
}

// SeedPick is one account chosen from a scan of a phrase, and the name it
// takes (none if empty).
type SeedPick struct {
	Scheme string `json:"scheme"`
	Index  uint32 `json:"index"`
	Name   string `json:"name,omitempty"`
}

// SeedCandidate is one account a phrase holds, as a scan found it: where,
// what it holds at the chain head, and whether the wallet has it already.
type SeedCandidate struct {
	Scheme     string `json:"scheme"`
	Index      uint32 `json:"index"`
	Path       string `json:"path"`
	Address    string `json:"address"`
	BalanceWei string `json:"balanceWei"` // empty while the node can't read the state
	Nonce      uint64 `json:"nonce"`
	Used       bool   `json:"used"` // it holds LAX or has sent a transaction
	InWallet   bool   `json:"inWallet"`
	// Reserved: it is at a quantum-safe account's ECDSA leg path, and
	// can't be picked (legReserved)
	Reserved bool `json:"reserved,omitempty"`
}

// seedMeta is what the wallet keeps of a phrase in wallet.json: nothing
// secret.
type seedMeta struct {
	Name      string `json:"name"`
	Confirmed bool   `json:"confirmed"`
	Next      uint32 `json:"next"` // the standard index the next account takes
	// Fingerprint is the public address of the phrase's first standard
	// account: it tells phrases apart without decrypting them, so the
	// same phrase isn't added twice
	Fingerprint string `json:"fingerprint"`
	// MadeHere: a new owner phrase the quantum-safe create flow made
	// (storeOwnerSeed), shown once and typed nowhere else: it has no
	// other copies to warn of (spec §6.1)
	MadeHere bool `json:"madeHere,omitempty"`
}

// seedRef ties an account to the phrase it comes from, and where.
type seedRef struct {
	Seed string `json:"seed"`
	Path string `json:"path"`
	// Added is when it was added, in unix milliseconds: a phrase's accounts
	// are listed in that order, its quantum-safe ones among them. 0 for
	// one added before it was kept, listed first.
	Added int64 `json:"added,omitempty"`
}

// schemePath is the path of account index under scheme.
func schemePath(scheme string, index uint32) (wallet.DerivationPath, error) {
	if index > maxSeedIndex {
		return nil, errors.New("wallet: account index out of range")
	}
	switch scheme {
	case SchemeStandard:
		p := append(wallet.DerivationPath{}, wallet.DefaultBaseDerivationPath...)
		p[len(p)-1] = index
		return p, nil
	case SchemeLedgerLive:
		p := append(wallet.DerivationPath{}, wallet.DefaultBaseDerivationPath...)
		p[2] = 0x80000000 + index
		return p, nil
	case SchemeLegacy:
		p := append(wallet.DerivationPath{}, wallet.LegacyLedgerBaseDerivationPath...)
		p[len(p)-1] = index
		return p, nil
	}
	return nil, fmt.Errorf("wallet: unknown derivation scheme %q", scheme)
}

// pqLegPath reports whether account index under scheme is at the path of a
// quantum-safe account's ECDSA leg on some chain: Ledger Live's
// m/44'/60'/n'/0/0 for n in {98, 99, 100} is m/44'/60'/A'/0/0, the leg of
// a phrase's first quantum-safe account (spec §6.2). Used as a plain
// account, its key would sign what a dApp asks, a typed-data request with
// the leg's own signature for any intent of that account among them.
func pqLegPath(scheme string, index uint32) bool {
	if scheme != SchemeLedgerLive {
		return false
	}
	path, err := schemePath(scheme, index)
	if err != nil {
		return false
	}
	// Chain 0 stands for every chain but mainnet and testnet
	for _, chainID := range []uint64{pq.MainnetChainID, pq.TestnetChainID, 0} {
		if leg, err := pq.ECDSALegPath(chainID, pq.Own, 0, 0); err == nil && leg.String() == path.String() {
			return true
		}
	}
	return false
}

// legReserved reports whether a scan leaves out the account index under
// scheme, and a pick of it is refused (spec §10.4): at an ECDSA leg's path,
// under a phrase whose legs are taken (ownsPQ: it owns quantum-safe
// accounts, did, or may as far as anyone looked: legsTaken), or that
// nothing was ever done with, so it isn't started on as a plain account
// before the phrase makes one. A used one under a phrase known to own none
// stays, to be brought in as what it is.
func legReserved(scheme string, index uint32, ownsPQ, used bool) bool {
	return pqLegPath(scheme, index) && (ownsPQ || !used)
}

// headReader is what the scans read of the chain's head state.
type headReader interface {
	GetBalance(util.Address) *big.Int
	GetNonce(util.Address) uint64
}

// headState is the node's head state, nil while stopped or snap syncing.
func (w *Wallet) headState() headReader {
	if w.node != nil {
		if prl := w.node.Parallax(); prl != nil {
			if st, err := prl.BlockChain().State(); err == nil {
				return st
			}
		}
	}
	return nil
}

// refuseLegPicks refuses picks that legReserved leaves out, addrOf telling
// the address of the i-th pick. One whose use can't be read (the node
// stopped) is refused, as the scan showed it.
func (w *Wallet) refuseLegPicks(picks []SeedPick, ownsPQ bool, addrOf func(i int) (util.Address, error)) error {
	var st headReader
	for i, p := range picks {
		if !pqLegPath(p.Scheme, p.Index) {
			continue
		}
		if ownsPQ {
			return ErrPQLegPath
		}
		addr, err := addrOf(i)
		if err != nil {
			return err
		}
		if st == nil {
			if st = w.headState(); st == nil {
				return ErrPQLegPath
			}
		}
		if legReserved(p.Scheme, p.Index, false, st.GetBalance(addr).Sign() > 0 || st.GetNonce(addr) > 0) {
			return ErrPQLegPath
		}
	}
	return nil
}

// standardIndex reports the index of a path under the standard scheme.
func standardIndex(path string) (uint32, bool) {
	p, err := wallet.ParseDerivationPath(path)
	base := wallet.DefaultBaseDerivationPath
	if err != nil || len(p) != len(base) {
		return 0, false
	}
	for i := 0; i < len(base)-1; i++ {
		if p[i] != base[i] {
			return 0, false
		}
	}
	return p[len(p)-1], true
}

// entropyFromWords reads a phrase as typed: any case, any spacing. Its words
// must be BIP-39 English words and its checksum must hold.
func entropyFromWords(mnemonic string) ([]byte, error) {
	words := strings.Fields(strings.ToLower(mnemonic))
	switch len(words) {
	case 12, 15, 18, 21, 24:
	default:
		return nil, ErrBadMnemonic
	}
	phrase := strings.Join(words, " ")
	if !bip39.IsMnemonicValid(phrase) {
		return nil, ErrBadMnemonic
	}
	entropy, err := bip39.EntropyFromMnemonic(phrase)
	if err != nil {
		return nil, ErrBadMnemonic
	}
	return entropy, nil
}

// normPassphrase puts a BIP-39 passphrase in the form BIP-39 hashes (NFKD),
// as Trezor and Ledger do, so one typed with accents restores the same
// accounts there. Spaces count: it is otherwise kept as typed.
func normPassphrase(p string) (string, error) {
	if len(p) > maxPassphrase || !utf8.ValidString(p) {
		return "", ErrLongPassphrase
	}
	return norm.NFKD.String(p), nil
}

// fingerprint is the address of a phrase's first standard account under a
// passphrase: public, and the same for the same phrase and passphrase.
func fingerprint(entropy []byte, passphrase string) (string, error) {
	path, _ := schemePath(SchemeStandard, 0)
	return deriveAddress(entropy, passphrase, path)
}

// phraseFingerprint is the fingerprint of a phrase typed, its passphrase
// normalised.
func phraseFingerprint(words, passphrase string) (string, error) {
	entropy, err := entropyFromWords(words)
	if err != nil {
		return "", err
	}
	defer clear(entropy)
	return fingerprint(entropy, passphrase)
}

// typedLegsTaken reports whether a phrase typed (not in the wallet) has its
// Ledger Live accounts at the ECDSA legs' paths kept for quantum-safe
// accounts: a restore of it found some (PQRestore, its dry run as an
// import shows it included), or none has looked where they can be made
// (an import with no dry run, as onboarding's): what isn't known to be
// free is kept (legsTaken).
func (w *Wallet) typedLegsTaken(entropy []byte, passphrase string) bool {
	fp, err := fingerprint(entropy, passphrase)
	if err != nil {
		return true
	}
	if owns, ok := w.pq.typedOwners.Load(fp); ok {
		return owns.(bool)
	}
	return w.PQAvailable()
}

// ScanSeed lists count accounts of a phrase (with passphrase) under scheme
// from index from, with what each holds, read from the node's state at its
// head, so the user can choose which to bring in. Nothing is stored.
func (w *Wallet) ScanSeed(words, passphrase, scheme string, from, count uint32) ([]SeedCandidate, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	if count == 0 || count > maxScan || from > maxSeedIndex {
		return nil, errors.New("wallet: scan out of range")
	}
	entropy, err := entropyFromWords(words)
	if err != nil {
		return nil, err
	}
	defer clear(entropy)
	if passphrase, err = normPassphrase(passphrase); err != nil {
		return nil, err
	}
	// A phrase the wallet holds is scanned by ScanWalletSeed: one typed
	// here is new to it, and owns quantum-safe accounts as a restore of it
	// found, kept as owning them while none has looked
	return w.scan(entropy, passphrase, scheme, from, count, w.typedLegsTaken(entropy, passphrase))
}

// ScanWalletSeed is ScanSeed for a phrase the wallet holds, once the
// wallet password opens it, so the accounts it has beyond those in the
// wallet can be found without typing its words again.
func (w *Wallet) ScanWalletSeed(seedID, password, scheme string, from, count uint32) ([]SeedCandidate, error) {
	if err := w.requireOpen(); err != nil {
		return nil, err
	}
	if count == 0 || count > maxScan || from > maxSeedIndex {
		return nil, errors.New("wallet: scan out of range")
	}
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	_, s, _, err := w.seedFor(seedID, password)
	if err != nil {
		return nil, err
	}
	entropy, pass, err := openSeed(s, password)
	if err != nil {
		return nil, err
	}
	defer clear(entropy)
	defer clear(pass)
	return w.scan(entropy, string(pass), scheme, from, count, w.legsTaken(seedID))
}

// scan is ScanSeed once the phrase is read: its entropy, and its
// passphrase normalised. ownsPQ: the phrase owns quantum-safe accounts.
func (w *Wallet) scan(entropy []byte, passphrase, scheme string, from, count uint32, ownsPQ bool) ([]SeedCandidate, error) {
	return w.candidates(scheme, from, count, ownsPQ, func(path wallet.DerivationPath) (string, error) {
		return deriveAddress(entropy, passphrase, path)
	})
}

// candidates lists count accounts under scheme from index from, each's
// address told by derive (from a phrase, or on a hardware wallet), with
// what it holds at the chain head. Those at an ECDSA leg's path that
// legReserved leaves out are listed Reserved, so the list keeps its
// indexes; ownsPQ: the phrase owns quantum-safe accounts.
func (w *Wallet) candidates(scheme string, from, count uint32, ownsPQ bool, derive func(wallet.DerivationPath) (string, error)) ([]SeedCandidate, error) {
	// The head state, if the node has one: missing while stopped or snap
	// syncing, when the scan shows addresses only
	state := w.headState()

	out := make([]SeedCandidate, 0, count)
	for i := from; i < from+count; i++ {
		path, err := schemePath(scheme, i)
		if err != nil {
			return nil, err
		}
		hexAddr, err := derive(path)
		if err != nil {
			return nil, err
		}
		addr := util.HexToAddress(hexAddr)
		c := SeedCandidate{Scheme: scheme, Index: i, Path: path.String(), Address: hexAddr, InWallet: w.hasAccount(addr)}
		if state != nil {
			bal := state.GetBalance(addr)
			c.BalanceWei = bal.String()
			c.Nonce = state.GetNonce(addr)
			c.Used = bal.Sign() > 0 || c.Nonce > 0
		}
		c.Reserved = legReserved(scheme, i, ownsPQ, c.Used)
		out = append(out, c)
	}
	return out, nil
}

// CreateSeed makes a new recovery phrase from the operating system's random
// source, with passphrase if not empty, and its first account. The phrase
// is encrypted with the wallet password (set by this call if the wallet
// has none yet). The words are returned once, for the user to write down.
func (w *Wallet) CreateSeed(name, password, passphrase string) (SeedPhrase, error) {
	if err := w.requireOpen(); err != nil {
		return SeedPhrase{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return SeedPhrase{}, err
	}
	if passphrase, err = normPassphrase(passphrase); err != nil {
		return SeedPhrase{}, err
	}
	entropy, err := bip39.NewEntropy(seedEntropyBits)
	if err != nil {
		return SeedPhrase{}, err
	}
	defer clear(entropy)
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return SeedPhrase{}, err
	}

	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	first, _ := schemePath(SchemeStandard, 0)
	id, acc, err := w.storeSeed(entropy, passphrase, []string{name}, password, false, []wallet.DerivationPath{first})
	if err != nil {
		return SeedPhrase{}, err
	}
	logging.Info("Created a recovery phrase", "account", acc.Address)
	return SeedPhrase{SeedID: id, Words: strings.Fields(mnemonic), Passphrase: passphrase, Account: acc}, nil
}

// NewSeedWords makes the words of a new recovery phrase from the operating
// system's random source, 12 (128 bits, as MetaMask makes) or 24 (256
// bits, as hardware wallets do), for the user to write down and confirm
// before anything is stored: CreateSeedWords stores them once they have,
// with the passphrase chosen then, if any.
func (w *Wallet) NewSeedWords(count int) ([]string, error) {
	var bits int
	switch count {
	case 12:
		bits = 128
	case 24:
		bits = 256
	default:
		return nil, errors.New("wallet: a new recovery phrase has 12 or 24 words")
	}
	entropy, err := bip39.NewEntropy(bits)
	if err != nil {
		return nil, err
	}
	defer clear(entropy)
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return nil, err
	}
	return strings.Fields(mnemonic), nil
}

// CreateSeedWords stores a recovery phrase NewSeedWords made, with
// passphrase if not empty, encrypted with the wallet password, and makes
// its first account, named name and selected. confirmed records whether
// the user proved they wrote the words down.
func (w *Wallet) CreateSeedWords(name, mnemonic, passphrase, password string, confirmed bool) (WalletAccount, error) {
	if err := w.requireOpen(); err != nil {
		return WalletAccount{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return WalletAccount{}, err
	}
	entropy, err := entropyFromWords(mnemonic)
	if err != nil {
		return WalletAccount{}, err
	}
	defer clear(entropy)
	if passphrase, err = normPassphrase(passphrase); err != nil {
		return WalletAccount{}, err
	}

	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	first, _ := schemePath(SchemeStandard, 0)
	_, acc, err := w.storeSeed(entropy, passphrase, []string{name}, password, confirmed, []wallet.DerivationPath{first})
	if err != nil {
		return WalletAccount{}, err
	}
	logging.Info("Created a recovery phrase", "account", acc.Address)
	return acc, nil
}

// ImportSeed brings a recovery phrase (with passphrase if not empty) into
// the wallet, encrypted with the wallet password, and makes the accounts
// picked from a scan of it (the first standard account when none are),
// each with its pick's name. A name given goes to the first instead.
func (w *Wallet) ImportSeed(name, mnemonic, passphrase, password string, picks []SeedPick) (WalletAccount, error) {
	if err := w.requireOpen(); err != nil {
		return WalletAccount{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return WalletAccount{}, err
	}
	entropy, err := entropyFromWords(mnemonic)
	if err != nil {
		return WalletAccount{}, err
	}
	defer clear(entropy)
	if passphrase, err = normPassphrase(passphrase); err != nil {
		return WalletAccount{}, err
	}
	if len(picks) == 0 {
		picks = []SeedPick{{Scheme: SchemeStandard, Index: 0}}
	}
	paths, names, err := pickedPaths(picks)
	if err != nil {
		return WalletAccount{}, err
	}
	// The name given goes to the first, before any its pick has
	if name != "" {
		names[0] = name
	}
	// Owning quantum-safe accounts as its restore's dry run found, before
	// they're brought in with it, or with no dry run to say: its legs'
	// paths are kept
	if err := w.refuseLegPicks(picks, w.typedLegsTaken(entropy, passphrase), func(i int) (util.Address, error) {
		addr, err := deriveAddress(entropy, passphrase, paths[i])
		return util.HexToAddress(addr), err
	}); err != nil {
		return WalletAccount{}, err
	}

	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	// The user brought the words: they are already written down
	_, acc, err := w.storeSeed(entropy, passphrase, names, password, true, paths)
	if err != nil {
		return WalletAccount{}, err
	}
	logging.Info("Imported a recovery phrase", "account", acc.Address, "accounts", len(paths))
	return acc, nil
}

// pickedPaths is where the accounts picked from a scan are, and the names
// they take.
func pickedPaths(picks []SeedPick) ([]wallet.DerivationPath, []string, error) {
	if len(picks) > maxScan*3 {
		return nil, nil, errors.New("wallet: too many accounts picked")
	}
	paths := make([]wallet.DerivationPath, len(picks))
	names := make([]string, len(picks))
	for i, p := range picks {
		var err error
		if paths[i], err = schemePath(p.Scheme, p.Index); err != nil {
			return nil, nil, err
		}
		if names[i], err = cleanName(p.Name); err != nil {
			return nil, nil, err
		}
	}
	return paths, names, nil
}

// storeSeed adds a phrase to the vault, encrypted with the wallet password,
// and makes the accounts at paths from it, each named by names (in step
// with paths), the first selected. The caller holds w.keyMu.
func (w *Wallet) storeSeed(entropy []byte, passphrase string, names []string, password string, confirmed bool, paths []wallet.DerivationPath) (string, WalletAccount, error) {
	v, err := w.unlockVault(password)
	if err != nil {
		return "", WalletAccount{}, err
	}
	fp, err := fingerprint(entropy, passphrase)
	if err != nil {
		return "", WalletAccount{}, err
	}
	w.mu.Lock()
	for _, s := range w.meta.Seeds {
		if s.Fingerprint == fp {
			w.mu.Unlock()
			return "", WalletAccount{}, ErrSeedExists
		}
	}
	w.mu.Unlock()
	id, err := newSeedID()
	if err != nil {
		return "", WalletAccount{}, err
	}
	s := vaultSeed{ID: id}
	if s.Entropy, err = encrypt(entropy, password); err != nil {
		return "", WalletAccount{}, err
	}
	if passphrase != "" {
		p, err := encrypt([]byte(passphrase), password)
		if err != nil {
			return "", WalletAccount{}, err
		}
		s.Passphrase = &p
	}
	v.Seeds = append(v.Seeds, s)
	if err := w.saveVault(v); err != nil {
		return "", WalletAccount{}, err
	}

	var first string
	next := uint32(0)
	for i, path := range paths {
		addr, err := w.deriveAccount(entropy, passphrase, id, path, names[i], password)
		if err != nil {
			if i == 0 {
				// Without its first account the phrase is of no use: take it out
				v.Seeds = v.Seeds[:len(v.Seeds)-1]
				_ = w.saveVault(v)
			}
			return "", WalletAccount{}, err
		}
		if first == "" {
			first = addr
		}
		if idx, ok := standardIndex(path.String()); ok && idx+1 > next {
			next = idx + 1
		}
	}

	w.mu.Lock()
	w.meta.Seeds[id] = seedMeta{Name: fmt.Sprintf("Recovery phrase %d", len(v.Seeds)), Confirmed: confirmed, Next: next, Fingerprint: fp}
	// An owner phrase comes with no plain account: the selection stays
	if first != "" {
		w.meta.Selected = first
	}
	err = w.saveMeta()
	w.mu.Unlock()
	if err != nil {
		logging.Warn("Failed to save the wallet's labels", "err", err)
	}
	if first == "" {
		return id, WalletAccount{}, nil
	}
	return id, w.accountView(first), nil
}

// ownerSeedWords is how many words a quantum-safe account's new owner
// phrase has: 24, 256 bits, the single root of its post-quantum security
// (spec §6.1).
const ownerSeedWords = 24

var ErrOwnerSeedLength = errors.New("wallet: a new quantum-safe account's recovery phrase has 24 words")

// storeOwnerSeed keeps a new owner phrase for quantum-safe accounts: 24
// words, with no plain account derived from it (spec §6.1; implementation
// plan §5.2). The caller holds w.pq.mu and w.keyMu.
func (w *Wallet) storeOwnerSeed(mnemonic, passphrase, password string, confirmed bool) (string, error) {
	if len(strings.Fields(mnemonic)) != ownerSeedWords {
		return "", ErrOwnerSeedLength
	}
	entropy, err := entropyFromWords(mnemonic)
	if err != nil {
		return "", err
	}
	defer clear(entropy)
	if passphrase, err = normPassphrase(passphrase); err != nil {
		return "", err
	}
	id, _, err := w.storeSeed(entropy, passphrase, nil, password, confirmed, nil)
	if err != nil {
		return "", err
	}
	// Made here and shown once: the weakest-copy warning has nothing to
	// warn of for it (spec §6.1)
	w.mu.Lock()
	if m, ok := w.meta.Seeds[id]; ok {
		m.MadeHere = true
		w.meta.Seeds[id] = m
		if err := w.saveMeta(); err != nil {
			logging.Warn("Failed to save the wallet's labels", "err", err)
		}
	}
	w.mu.Unlock()
	return id, nil
}

// seedFor returns the vault's phrase with id, once password proves to be
// the wallet's. The caller holds w.keyMu.
func (w *Wallet) seedFor(id, password string) (*vaultFile, vaultSeed, int, error) {
	v, err := w.loadVault()
	if err != nil {
		return nil, vaultSeed{}, -1, err
	}
	if v == nil {
		return nil, vaultSeed{}, -1, ErrUnknownSeed
	}
	for i, s := range v.Seeds {
		if s.ID == id {
			if err := verifyPassword(v, password); err != nil {
				return nil, vaultSeed{}, -1, err
			}
			return v, s, i, nil
		}
	}
	return nil, vaultSeed{}, -1, ErrUnknownSeed
}

// DeriveAccount makes the next standard account from a recovery phrase.
func (w *Wallet) DeriveAccount(seedID, name, password string) (WalletAccount, error) {
	if err := w.requireOpen(); err != nil {
		return WalletAccount{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return WalletAccount{}, err
	}
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	_, s, _, err := w.seedFor(seedID, password)
	if err != nil {
		return WalletAccount{}, err
	}
	entropy, pass, err := openSeed(s, password)
	if err != nil {
		return WalletAccount{}, err
	}
	defer clear(entropy)
	defer clear(pass)

	w.mu.Lock()
	index := w.meta.Seeds[seedID].Next
	w.mu.Unlock()
	// An index whose account is already in the wallet (imported on its own)
	// is skipped: the user asked for a new one
	for tries := 0; tries < 100; tries++ {
		path, err := schemePath(SchemeStandard, index)
		if err != nil {
			return WalletAccount{}, err
		}
		index++
		addr, err := deriveAddress(entropy, string(pass), path)
		if err != nil {
			return WalletAccount{}, err
		}
		if w.hasAccount(util.HexToAddress(addr)) {
			continue
		}
		if _, err := w.deriveAccount(entropy, string(pass), seedID, path, name, password); err != nil {
			return WalletAccount{}, err
		}
		w.mu.Lock()
		m := w.meta.Seeds[seedID]
		m.Next = index
		w.meta.Seeds[seedID] = m
		err = w.saveMeta()
		w.mu.Unlock()
		if err != nil {
			logging.Warn("Failed to save the wallet's labels", "err", err)
		}
		logging.Info("Derived an account from a recovery phrase", "address", addr, "path", path)
		return w.accountView(addr), nil
	}
	return WalletAccount{}, errors.New("wallet: no free account index found")
}

// AddSeedAccounts makes the accounts picked from a scan of a phrase the
// wallet holds (ScanWalletSeed), each with its pick's name, skipping those
// already in the wallet. The
// first one made is returned; the account selected stays so, as these add
// to a phrase the user has rather than bring in a new one. The standard
// index carries on after the picks.
func (w *Wallet) AddSeedAccounts(seedID, password string, picks []SeedPick) (WalletAccount, error) {
	if err := w.requireOpen(); err != nil {
		return WalletAccount{}, err
	}
	if len(picks) == 0 {
		return WalletAccount{}, errors.New("wallet: no accounts picked")
	}
	paths, names, err := pickedPaths(picks)
	if err != nil {
		return WalletAccount{}, err
	}
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	_, s, _, err := w.seedFor(seedID, password)
	if err != nil {
		return WalletAccount{}, err
	}
	entropy, pass, err := openSeed(s, password)
	if err != nil {
		return WalletAccount{}, err
	}
	defer clear(entropy)
	defer clear(pass)
	if err := w.refuseLegPicks(picks, w.legsTaken(seedID), func(i int) (util.Address, error) {
		addr, err := deriveAddress(entropy, string(pass), paths[i])
		return util.HexToAddress(addr), err
	}); err != nil {
		return WalletAccount{}, err
	}

	w.mu.Lock()
	next := w.meta.Seeds[seedID].Next
	selected := w.meta.Selected
	w.mu.Unlock()
	// deriveAccount selects each account it makes: the one selected before
	// stays so (or, with none, the first made), on failure part-way too
	defer func() {
		if selected != "" {
			w.mu.Lock()
			w.meta.Selected = selected
			w.mu.Unlock()
		}
	}()
	var first string
	for i, path := range paths {
		addr, err := deriveAddress(entropy, string(pass), path)
		if err != nil {
			return WalletAccount{}, err
		}
		if w.hasAccount(util.HexToAddress(addr)) {
			continue
		}
		if _, err := w.deriveAccount(entropy, string(pass), seedID, path, names[i], password); err != nil {
			return WalletAccount{}, err
		}
		if first == "" {
			first = addr
		}
		if idx, ok := standardIndex(path.String()); ok && idx+1 > next {
			next = idx + 1
		}
	}
	if first == "" {
		return WalletAccount{}, ErrAccountsInWallet
	}

	w.mu.Lock()
	m := w.meta.Seeds[seedID]
	m.Next = next
	w.meta.Seeds[seedID] = m
	if selected != "" {
		w.meta.Selected = selected
	}
	err = w.saveMeta()
	w.mu.Unlock()
	if err != nil {
		logging.Warn("Failed to save the wallet's labels", "err", err)
	}
	logging.Info("Added accounts from a recovery phrase", "account", first, "picked", len(paths))
	return w.accountView(first), nil
}

// RevealSeed returns a recovery phrase's words, and its passphrase if it has
// one, to its owner, once the wallet password opens it.
func (w *Wallet) RevealSeed(seedID, password string) (SeedPhrase, error) {
	if err := w.requireOpen(); err != nil {
		return SeedPhrase{}, err
	}
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	_, s, _, err := w.seedFor(seedID, password)
	if err != nil {
		return SeedPhrase{}, err
	}
	entropy, pass, err := openSeed(s, password)
	if err != nil {
		return SeedPhrase{}, err
	}
	defer clear(entropy)
	defer clear(pass)
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return SeedPhrase{}, err
	}
	return SeedPhrase{SeedID: seedID, Words: strings.Fields(mnemonic), Passphrase: string(pass)}, nil
}

// ConfirmSeed records that the user wrote a recovery phrase down and proved
// it by retyping some of its words: the accounts made from it are backed
// up from then on.
func (w *Wallet) ConfirmSeed(seedID string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	m, ok := w.meta.Seeds[seedID]
	if !ok {
		return ErrUnknownSeed
	}
	m.Confirmed = true
	w.meta.Seeds[seedID] = m
	return w.saveMeta()
}

// RenameSeed labels a recovery phrase; an empty name keeps the old one.
func (w *Wallet) RenameSeed(seedID, name string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	name, err := cleanName(name)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	m, ok := w.meta.Seeds[seedID]
	if !ok {
		return ErrUnknownSeed
	}
	if name != "" {
		m.Name = name
	}
	w.meta.Seeds[seedID] = m
	return w.saveMeta()
}

// RemoveSeed deletes a recovery phrase and every account made from it,
// once the wallet password proves the user holds it. Without the words
// written down, their funds are lost for good.
func (w *Wallet) RemoveSeed(seedID, password string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	// Its quantum-safe accounts' lock first (pqstore.go), held throughout:
	// none is made from the phrase while it goes
	w.pq.mu.Lock()
	defer w.pq.mu.Unlock()
	store, err := w.loadPQLocked()
	if err != nil {
		return err
	}
	for _, a := range store.Accounts {
		if a.SeedID == seedID {
			return ErrSeedOwnsPQ
		}
	}
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	v, _, i, err := w.seedFor(seedID, password)
	if err != nil {
		return err
	}
	// Its accounts first: while the phrase stays, a failure partway loses
	// nothing, the phrase can make them again
	w.mu.Lock()
	var addrs []string
	for addr, ref := range w.meta.SeedOf {
		if ref.Seed == seedID {
			addrs = append(addrs, addr)
		}
	}
	w.mu.Unlock()
	sort.Strings(addrs)
	for _, addr := range addrs {
		// Only one the wallet also holds as a key file has one to delete
		acc, err := w.keys().Find(wallet.Account{Address: util.HexToAddress(addr)})
		if err != nil {
			continue
		}
		if err := w.keys().Delete(acc, password); err != nil {
			if errors.Is(err, keystore.ErrDecrypt) {
				return fmt.Errorf("%w: %s", ErrKeyMismatch, addr)
			}
			return err
		}
	}
	v.Seeds = append(v.Seeds[:i], v.Seeds[i+1:]...)
	// Nothing of the phrase left behind, not even a previous version
	if err := w.saveVaultOnly(v); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, addr := range addrs {
		delete(w.meta.SeedOf, addr)
		delete(w.meta.Names, addr)
		delete(w.meta.BackedUp, addr)
		if w.meta.Selected == addr {
			w.meta.Selected = ""
		}
	}
	delete(w.meta.Seeds, seedID)
	logging.Info("Removed a recovery phrase", "accounts", len(addrs))
	if err := w.saveMeta(); err != nil {
		return err
	}
	// Its removed quantum-safe accounts' numbers go with it: imported
	// again, it starts as on a new computer, and Find accounts brings back
	// what it made
	if n := len(store.Removed); n > 0 {
		store.Removed = slices.DeleteFunc(store.Removed, func(r pqRemoved) bool { return r.SeedID == seedID })
		if len(store.Removed) != n {
			if err := w.savePQLocked(store); err != nil {
				logging.Warn("Failed to forget a removed phrase's quantum-safe accounts", "err", err)
			}
		}
	}
	return nil
}

// seedInfos lists the wallet's phrases for the frontend, in the order they
// were added. The caller holds w.mu.
func (w *Wallet) seedInfosLocked(v *vaultFile) []SeedInfo {
	out := []SeedInfo{}
	if v == nil {
		return out
	}
	counts := map[string]int{}
	for _, ref := range w.meta.SeedOf {
		counts[ref.Seed]++
	}
	for _, s := range v.Seeds {
		m := w.meta.Seeds[s.ID]
		out = append(out, SeedInfo{
			ID:            s.ID,
			Name:          m.Name,
			Confirmed:     m.Confirmed,
			HasPassphrase: s.Passphrase != nil,
			Accounts:      counts[s.ID],
			QuantumSafe:   w.ownsPQ(s.ID),
			MadeHere:      m.MadeHere,
		})
	}
	return out
}

// deriveAccount makes the account at path from a phrase, recording where
// it came from: its key is derived again as it signs (keys.go), and kept
// nowhere. An account already in the wallet is recorded as the phrase's
// all the same. It returns the address. The caller holds w.keyMu.
func (w *Wallet) deriveAccount(entropy []byte, passphrase, seedID string, path wallet.DerivationPath, name, password string) (string, error) {
	addr, err := deriveAddress(entropy, passphrase, path)
	if err != nil {
		return "", err
	}
	w.mu.Lock()
	if name != "" {
		w.meta.Names[addr] = name
	}
	ref := seedRef{Seed: seedID, Path: path.String(), Added: nextAdded()}
	if old, ok := w.meta.SeedOf[addr]; ok && old.Seed == seedID && old.Path == ref.Path {
		ref.Added = old.Added // recorded again: it keeps its place
	}
	w.meta.SeedOf[addr] = ref
	w.meta.Selected = addr
	w.mu.Unlock()
	return addr, nil
}

// deriveAddress is the address of the account at path.
func deriveAddress(entropy []byte, passphrase string, path wallet.DerivationPath) (string, error) {
	priv, err := deriveKey(entropy, passphrase, path)
	if err != nil {
		return "", err
	}
	defer zeroPrivateKey(priv)
	return crypto.PubkeyToAddress(priv.PublicKey).Hex(), nil
}

// deriveKey derives the private key at a BIP-32 path from a BIP-39 phrase's
// entropy and passphrase (already normalised; empty for none). Every
// intermediate secret is cleared on the way.
func deriveKey(entropy []byte, passphrase string, path wallet.DerivationPath) (*ecdsa.PrivateKey, error) {
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return nil, err
	}
	seed := bip39.NewSeed(mnemonic, passphrase)
	defer clear(seed)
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

// accountView is an account as the frontend shows it. The caller must not
// hold w.mu.
func (w *Wallet) accountView(address string) WalletAccount {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.viewLocked(address)
}

// viewLocked is accountView for a caller holding w.mu.
func (w *Wallet) viewLocked(address string) WalletAccount {
	ref, fromSeed := w.meta.SeedOf[address]
	index, standard := standardIndex(ref.Path)
	hw, _ := w.hardwareOfLocked(address)
	watch := false
	for _, a := range w.meta.Watch {
		if a == address {
			watch = true
		}
	}
	return WalletAccount{
		ID:             address,
		Kind:           KindStandard,
		Address:        address,
		Name:           w.meta.Names[address],
		WatchOnly:      watch,
		BackedUp:       w.meta.BackedUp[address] || fromSeed && w.meta.Seeds[ref.Seed].Confirmed,
		FromSeed:       fromSeed,
		SeedID:         ref.Seed,
		SeedPath:       ref.Path,
		SeedIndex:      index,
		SeedStandard:   fromSeed && standard,
		Hardware:       hw.Device,
		HardwarePath:   hw.Path,
		HardwareWallet: hw.Wallet,
		SignedMessage:  w.signedHere(address),
	}
}

// writePrivateFile writes data to path atomically, readable by its owner
// only.
func writePrivateFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	// The rename is in the folder: synced too, a power cut can't undo it
	// (Windows can't open a folder to sync it, and needs no telling)
	syncDir(filepath.Dir(path))
	return nil
}

// syncDir writes a folder's entries out to the disk, as far as the
// system lets it.
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	_ = d.Sync()
	d.Close()
}
