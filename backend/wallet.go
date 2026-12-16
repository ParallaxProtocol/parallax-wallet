// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"context"
	"crypto/ecdsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	parallax "github.com/ParallaxProtocol/parallax/v2"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/kernel/chainparams"
	"github.com/ParallaxProtocol/parallax/v2/logging"
	"github.com/ParallaxProtocol/parallax/v2/primitives/types"
	"github.com/ParallaxProtocol/parallax/v2/rpc/client"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/wallet"
	"github.com/ParallaxProtocol/parallax/v2/wallet/keystore"
)

// The wallet keeps its keys in the daemon's own encrypted keystore
// (wallet/keystore: Web3 Secret Storage, scrypt and AES-128-CTR, the files
// parallaxd and parallax-wallet read and write), with the standard scrypt
// cost. Its directory is in the user's config directory, apart from the
// chain data a resync may delete, and the keystore is never attached to the
// node: no RPC client can list its accounts or ask them to sign.
//
// No account is ever unlocked. A key is decrypted only for the one action
// its password was given for (signing a transaction, checking a backup,
// changing the password) and zeroed as soon as it is done.

// Errors the frontend recognises, by message, to say them in the user's
// language. Keep them in step with WALLET_ERRORS in frontend/src/lib/api.ts.
var (
	ErrWrongPassword     = errors.New("wallet: wrong password")
	ErrWeakPassword      = fmt.Errorf("wallet: the password must be at least %d characters", minPasswordLen)
	ErrLongPassword      = fmt.Errorf("wallet: the password must be at most %d characters", maxPasswordLen)
	ErrUnknownAccount    = errors.New("wallet: no such account in this wallet")
	ErrAccountExists     = errors.New("wallet: this account is already in the wallet")
	ErrBadPrivateKey     = errors.New("wallet: not a valid private key")
	ErrBadKeyfile        = errors.New("wallet: not a valid keystore file")
	ErrWrongFilePassword = errors.New("wallet: wrong password for the keystore file")
	ErrBadRecipient      = errors.New("wallet: not a valid recipient address")
	ErrBadChecksum       = errors.New("wallet: the recipient address fails its checksum")
	ErrBadAmount         = errors.New("wallet: not a valid amount")
	ErrBadFee            = errors.New("wallet: not a valid fee")
	// ErrRequote: the recipient became a contract after the quote, so the
	// quoted gas would make the send fail and cost its fee (B4)
	ErrRequote         = errors.New("wallet: the recipient is now a contract: review the send again")
	ErrFeeTooLow       = errors.New("wallet: the fee is below what the node suggests")
	ErrNodeStopped     = errors.New("wallet: the node is not running")
	ErrNodeSyncing     = errors.New("wallet: the node is still syncing")
	ErrNoPeers         = errors.New("wallet: the node has no peers to send the transaction to")
	ErrInsufficientFee = errors.New("wallet: the balance does not cover the amount and the fee")
	ErrWatchOnly       = errors.New("wallet: this account is watch-only: its key is on an offline signer")
)

const (
	// minPasswordLen is the shortest password the wallet encrypts a key
	// with. scrypt makes every guess cost about a second, but only a
	// password long enough to have many possibilities makes that matter.
	minPasswordLen = 8
	// maxPasswordLen bounds what reaches scrypt, which hashes any length.
	maxPasswordLen = 1024
	// maxKeyfileBytes bounds an imported keystore file: real ones are
	// under a kilobyte.
	maxKeyfileBytes = 64 << 10
	// maxNameLen bounds an account's label, in characters.
	maxNameLen = 64
)

// The scrypt cost keys are encrypted at: the keystore's standard, about a
// second and 256 MB per encryption or decryption. Tests lower it.
var walletScryptN, walletScryptP = keystore.StandardScryptN, keystore.StandardScryptP

// WalletAccount is one account of the wallet.
type WalletAccount struct {
	// ID is what the app knows the account by: its address for a standard
	// account, its pqID for a quantum-safe one, which the PQ* methods take
	// (pqinfo.go)
	ID string `json:"id"`
	// Kind is KindStandard or KindPQ
	Kind    string `json:"kind"`
	Address string `json:"address"` // EIP-55 checksummed; a quantum-safe account's from the start, before its activation too
	Name    string `json:"name"`
	// WatchOnly marks an account whose key is on an offline signer: the
	// wallet follows its balance and activity, and sends from it by
	// signing request (offline.go)
	WatchOnly bool `json:"watchOnly"`
	// BackedUp is set once the user saved the key's backup, brought the key
	// from elsewhere (an import), or confirmed the recovery phrase it comes
	// from: until then this computer holds the only copy.
	BackedUp bool `json:"backedUp"`
	// FromSeed is set for an account made from recovery phrase SeedID, at
	// SeedPath; SeedStandard when that is m/44'/60'/0'/0/SeedIndex.
	FromSeed     bool   `json:"fromSeed"`
	SeedID       string `json:"seedId"`
	SeedPath     string `json:"seedPath"`
	SeedIndex    uint32 `json:"seedIndex"`
	SeedStandard bool   `json:"seedStandard"`
	// Hardware is the kind of device ("ledger" or "trezor") whose key the
	// account is, at HardwarePath; empty for one whose key is here
	// (hardware.go)
	Hardware     string `json:"hardware"`
	HardwarePath string `json:"hardwarePath"`
	// SignedMessage: it signed a message here, so its public key is out
	// even if it never sent
	SignedMessage bool `json:"signedMessage,omitempty"`
	// HardwareWallet is the hardware wallet it is on (HardwareWalletInfo's
	// ID), empty until a device that holds it has said which
	HardwareWallet string `json:"hardwareWallet"`
	// PQ is set on a quantum-safe account (pqinfo.go)
	PQ *WalletPQ `json:"pq,omitempty"`
}

// WalletInfo is the wallet as a whole: its accounts in creation order, the
// one the app shows, and where the keystore lives.
type WalletInfo struct {
	Accounts    []WalletAccount `json:"accounts"`
	Selected    string          `json:"selected"` // the selected account's ID; empty when there are no accounts
	KeystoreDir string          `json:"keystoreDir"`
	// HasPassword is set once the wallet password is; NeedsSetup when the
	// keystore has keys but the wallet no password yet.
	HasPassword bool `json:"hasPassword"`
	NeedsSetup  bool `json:"needsSetup"`
	// Locked is set while the wallet has a password and isn't unlocked
	// (session.go)
	Locked bool `json:"locked"`
	// Seeds are the recovery phrases, in the order they were added.
	Seeds []SeedInfo `json:"seeds"`
	// HardwareWallets are the hardware wallets it has accounts of, in the
	// order they were first seen (hardware.go)
	HardwareWallets []HardwareWalletInfo `json:"hardwareWallets"`
	// Damaged names what was found damaged as the wallet opened, and set
	// aside or taken from its previous version (sealed.go), until the app
	// has told the user (DismissDamaged): "vault", "labels", "contacts",
	// "requests", "signed", "pending".
	Damaged []string `json:"damaged"`
	// GroupOrder and AccountOrder are the order the user put the groups
	// and the accounts in (SetOrder), for the app to show them in; what
	// neither lists keeps its own place after what they do.
	GroupOrder   []string `json:"groupOrder"`
	AccountOrder []string `json:"accountOrder"`
	// PQAvailable: quantum-safe accounts can be made on the network the
	// node runs (pqaccount.go); where they can't, the app offers none
	PQAvailable bool `json:"pqAvailable"`
}

// walletMeta is what the wallet keeps beside the keystore: nothing secret,
// only labels and the selected account. Addresses are checksummed.
type walletMeta struct {
	Names    map[string]string `json:"names"`
	BackedUp map[string]bool   `json:"backedUp"`
	Selected string            `json:"selected"`
	// Seeds labels each recovery phrase by its id; SeedOf ties each account
	// made from one to it. Nothing here is secret: the phrases, in the
	// vault, are what derive the keys.
	Seeds  map[string]seedMeta `json:"seeds"`
	SeedOf map[string]seedRef  `json:"seedOf"`
	// Watch lists the watch-only accounts, in the order they were added
	Watch []string `json:"watch"`
	// Hardware lists the hardware wallet accounts, in the order they were
	// added: where each is on its device, nothing secret (hardware.go)
	Hardware []hardwareRef `json:"hardware"`
	// HardwareWallets names the hardware wallets those accounts are on
	HardwareWallets []hardwareWalletMeta `json:"hardwareWallets"`
	// GroupOrder and AccountOrder are the order the user put the account
	// groups (by the app's keys for them) and the accounts in, dragging
	// them in the account switcher (SetOrder). Only the order: what is in
	// each group isn't changed, nor Accounts' own order, which numbers
	// the unnamed ones.
	GroupOrder   []string `json:"groupOrder,omitempty"`
	AccountOrder []string `json:"accountOrder,omitempty"`
}

// Wallet is the app's own wallet. It is safe for concurrent use.
type Wallet struct {
	// ks is the keystore, opened afresh when the wallet is wiped (storage.go)
	ks       atomic.Pointer[keystore.KeyStore]
	dir      string
	metaPath string
	node     *NodeController
	// ready reports why the node can't send now, nil when it can. Tests
	// replace it: a private test chain has no peers.
	ready func() error

	mu   sync.Mutex // guards meta, metaOpen and the hooks
	meta walletMeta
	// metaOpen is set while the labels are open: the wallet is unlocked
	metaOpen        bool
	onOpen, onClose func()

	// keyMu admits one key decryption at a time: each takes scrypt's
	// 256 MB, and a send must assign its nonce, sign and submit before
	// the next one reads the pending nonce.
	keyMu sync.Mutex

	// The signing requests it follows and, on a signer, what it signed
	// (offline.go)
	reqOnce  sync.Once
	requests *requestStore
	signedMu sync.Mutex
	// pendMu guards the small sealed stores written as things happen: the
	// cancels it sent (cancels.go) and the notices it keeps (notices.go)
	pendMu sync.Mutex

	// The quantum-safe accounts' lock and state (pqstore.go), and the
	// deployment list they use (pqaccount.go)
	pq     pqState
	pqList pqDeploymentList
	// relayHTTP reaches each relay service (pqrelay.go)
	relayHTTP atomic.Pointer[func(relayerURL, account string) *http.Client]
	// pqRecon and tokens cache what history reads that's costly: a
	// quantum-safe account's reconciliation, and tokens' names
	pqRecon pqReconcileCache
	tokens  tokenMetaCache
	// histStats keeps how far each account's history has been counted (historystats.go)
	histStats historyStatsCache
	// pqFinal is how far PQActivity has told of final payments
	pqFinal pqFinalMark
	// bg runs the quantum-safe accounts' engine (pqbackground.go): while
	// the wallet is locked it holds no keys and signs nothing, it only
	// sends again what was signed
	bg background
	// pay is the payment requests' service over Nostr (payrequests_nostr.go)
	pay payService

	// damaged names the stores found damaged as the wallet opened, for
	// the app to tell, until it has (sealed.go)
	damagedMu sync.Mutex
	damaged   []string

	// The wallet password, kept while the wallet is unlocked (session.go)
	sess session

	// The Ledgers and Trezors connected (hardware.go)
	hw hardware
}

// NewWallet opens the wallet kept in configDir: the keystore in
// configDir/keystore, and beside it the vault and the sealed labels,
// which are read only as the wallet is unlocked (open).
func NewWallet(configDir string, node *NodeController) (*Wallet, error) {
	dir := filepath.Join(configDir, "keystore")
	// The keystore creates it on the first key with the same mode; made
	// now so the directory watcher has something to watch
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	w := &Wallet{
		dir:      dir,
		metaPath: filepath.Join(configDir, sealedMeta),
		node:     node,
		meta:     emptyMeta(),
	}
	w.ks.Store(keystore.NewKeyStore(dir, walletScryptN, walletScryptP))
	w.ready = w.nodeReady
	w.sess.forget = w.forget
	return w, nil
}

// keys is the wallet's keystore.
func (w *Wallet) keys() *keystore.KeyStore { return w.ks.Load() }

func emptyMeta() walletMeta {
	return walletMeta{Names: map[string]string{}, BackedUp: map[string]bool{}, Seeds: map[string]seedMeta{}, SeedOf: map[string]seedRef{}}
}

// SetOpenHooks registers what runs once the wallet's sealed files are
// open (onOpen, as it unlocks) and once they're forgotten (onClose, as it
// locks): the contacts read and drop their book there.
func (w *Wallet) SetOpenHooks(onOpen, onClose func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.onOpen, w.onClose = onOpen, onClose
}

// opened reports whether the labels are open: the wallet is unlocked.
func (w *Wallet) opened() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.metaOpen
}

// Locked reports whether the wallet has a password and isn't unlocked:
// what names its accounts (the logs among it) isn't to be read then.
func (w *Wallet) Locked() bool {
	if w.opened() {
		return false
	}
	v, err := w.loadVault()
	return err != nil || v != nil
}

// requireOpen is ErrLocked while the wallet is locked: everything but
// unlocking it, and deleting it, waits for that. A wallet with no
// password yet says so instead.
func (w *Wallet) requireOpen() error {
	if w.opened() {
		return nil
	}
	if v, err := w.loadVault(); err == nil && v == nil {
		return w.noVaultError()
	}
	return ErrLocked
}

// open reads the labels with the wallet key the session now holds,
// sealing first any file an earlier version kept in the clear, moving the
// phrases' fingerprints out of a vault that still has them, and removing
// the key files an earlier version kept for the phrases' accounts (keys.go)
// with password. The caller holds w.keyMu.
func (w *Wallet) open(password string) error {
	dir := filepath.Dir(w.metaPath)
	m := emptyMeta()
	if err := w.migratePlain(filepath.Join(dir, "wallet.json"), w.metaPath, sealedMeta, &m); err != nil {
		return err
	}
	for _, f := range []struct {
		legacy, path, name string
		v                  any
	}{
		{"requests.json", sealedRequests, sealedRequests, &[]PendingRequest{}},
		{"signed.json", sealedSigned, sealedSigned, &[]signedRecord{}},
	} {
		if err := w.migratePlain(filepath.Join(dir, f.legacy), filepath.Join(dir, f.path), f.name, f.v); err != nil {
			return err
		}
	}
	m = emptyMeta()
	if damaged, err := w.readSealedOrRecover(w.metaPath, sealedMeta, &m); err != nil {
		return err
	} else if damaged {
		w.noteDamaged("labels")
	}
	if m.Names == nil {
		m.Names = map[string]string{}
	}
	if m.BackedUp == nil {
		m.BackedUp = map[string]bool{}
	}
	if m.Seeds == nil {
		m.Seeds = map[string]seedMeta{}
	}
	if m.SeedOf == nil {
		m.SeedOf = map[string]seedRef{}
	}

	w.mu.Lock()
	w.meta, w.metaOpen = m, true
	onOpen := w.onOpen
	// A vault of format 1 kept the fingerprints beside the phrases
	if v, err := w.loadVault(); err == nil && v != nil {
		moved := false
		for i, seed := range v.Seeds {
			if seed.Fingerprint == "" {
				continue
			}
			sm := w.meta.Seeds[seed.ID]
			sm.Fingerprint = seed.Fingerprint
			w.meta.Seeds[seed.ID] = sm
			v.Seeds[i].Fingerprint = ""
			moved = true
		}
		if moved {
			if err := w.saveMeta(); err != nil {
				w.mu.Unlock()
				return err
			}
			// A previous version would still name them
			if err := w.saveVaultOnly(v); err != nil {
				w.mu.Unlock()
				return err
			}
		}
	}
	w.mu.Unlock()
	if err := w.dropPhraseKeyFiles(password); err != nil {
		logging.Warn("Failed to remove the phrases' accounts' key files", "err", err)
	}
	// The quantum-safe accounts' store isn't read here: open runs under
	// keyMu, which comes after the store's lock (Unlock reads it after)
	if onOpen != nil {
		onOpen()
	}
	return nil
}

// forget drops the labels from memory as the wallet locks, and what
// restores found of the phrases (noteLegOwner): a typed phrase's
// fingerprint names it, and what was found may be out of date by the next
// unlock. Until a restore looks again, their legs count as kept.
func (w *Wallet) forget() {
	w.mu.Lock()
	w.meta, w.metaOpen = emptyMeta(), false
	onClose := w.onClose
	w.mu.Unlock()
	w.pq.typedOwners.Clear()
	w.pq.seedOwners.Clear()
	if onClose != nil {
		onClose()
	}
}

// saveMeta seals the labels and writes them atomically; ErrLocked while
// they aren't open, so a locked wallet never writes over them. The caller
// holds w.mu.
func (w *Wallet) saveMeta() error {
	if !w.metaOpen {
		return ErrLocked
	}
	return w.WriteSealed(w.metaPath, sealedMeta, w.meta)
}

// Info lists the wallet's accounts: the key files, which the keystore
// orders by file name (it starts with the time each key was made or
// imported), the phrases' accounts, phrase by phrase, the hardware wallets'
// and the watch-only ones.
func (w *Wallet) Info() WalletInfo {
	accs := w.keys().Accounts()
	// Read before w.mu, which the store's lock comes before
	pqList := w.pqListIfOpen()
	pqAvailable := w.PQAvailable()
	v, err := w.loadVault()
	if err != nil {
		logging.Warn("Failed to read the wallet's vault", "err", err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// Locked, nothing about the accounts is told: not even how many
	if v != nil && !w.metaOpen {
		return WalletInfo{Accounts: []WalletAccount{}, KeystoreDir: w.dir, HasPassword: true, Locked: true, Seeds: []SeedInfo{}, HardwareWallets: []HardwareWalletInfo{}, Damaged: []string{}, GroupOrder: []string{}, AccountOrder: []string{}, PQAvailable: pqAvailable}
	}
	info := WalletInfo{
		Accounts:    make([]WalletAccount, 0, len(accs)),
		KeystoreDir: w.dir,
		HasPassword: v != nil,
		NeedsSetup:  v == nil && err == nil && len(accs) > 0,
		Locked:      v != nil && !w.Unlocked(),
		Seeds:       w.seedInfosLocked(v),
		// Named in the order they were first seen
		HardwareWallets: w.hardwareInfosLocked(),
		Damaged:         w.damagedStores(),
		GroupOrder:      append([]string{}, w.meta.GroupOrder...),
		AccountOrder:    append([]string{}, w.meta.AccountOrder...),
		PQAvailable:     pqAvailable,
	}
	selected := false
	for _, a := range accs {
		addr := a.Address.Hex()
		info.Accounts = append(info.Accounts, w.viewLocked(addr))
		if addr == w.meta.Selected {
			selected = true
		}
	}
	sel := w.meta.Selected
	for _, e := range w.phraseListLocked(v, pqList) {
		if e.pq == nil {
			info.Accounts = append(info.Accounts, w.viewLocked(e.addr))
			if e.addr == w.meta.Selected {
				selected = true
			}
			continue
		}
		info.Accounts = append(info.Accounts, w.pqWalletAccountLocked(*e.pq))
		// Selected by its ID; by its address too, chosen as one elsewhere
		if pqID(*e.pq) == sel || strings.EqualFold(e.pq.Address, sel) {
			selected, sel = true, pqID(*e.pq)
		}
	}
	for _, ref := range w.meta.Hardware {
		info.Accounts = append(info.Accounts, w.viewLocked(ref.Address))
		if ref.Address == w.meta.Selected {
			selected = true
		}
	}
	for _, addr := range w.meta.Watch {
		info.Accounts = append(info.Accounts, w.viewLocked(addr))
		if addr == w.meta.Selected {
			selected = true
		}
	}
	switch {
	case selected:
		info.Selected = sel
	case len(info.Accounts) > 0:
		// The selected key was removed (here or by another tool): fall
		// back to the first
		info.Selected = info.Accounts[0].ID
	}
	return info
}

// known returns a wallet account's address, one that signs (a key file's
// or a phrase's, keys.go) or a watch-only one, and whether it is
// watch-only.
func (w *Wallet) known(address string) (util.Address, bool, error) {
	if acc, err := w.find(address); err == nil {
		return acc.Address, false, nil
	}
	address = strings.TrimSpace(address)
	if util.IsHexAddress(address) && w.isWatched(util.HexToAddress(address)) {
		return util.HexToAddress(address), true, nil
	}
	return util.Address{}, false, ErrUnknownAccount
}

// isWatched reports whether addr is one of the watch-only accounts.
func (w *Wallet) isWatched(addr util.Address) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, a := range w.meta.Watch {
		if a == addr.Hex() {
			return true
		}
	}
	return false
}

// addresses lists every wallet account: the keys, the hardware wallets',
// then the watch-only ones; none while the wallet is locked.
func (w *Wallet) addresses() []util.Address {
	if !w.opened() {
		return nil
	}
	var out []util.Address
	for _, acc := range w.keys().Accounts() {
		out = append(out, acc.Address)
	}
	v, _ := w.loadVault()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, a := range w.phraseAccountsLocked(v) {
		out = append(out, util.HexToAddress(a))
	}
	for _, ref := range w.meta.Hardware {
		out = append(out, util.HexToAddress(ref.Address))
	}
	for _, a := range w.meta.Watch {
		out = append(out, util.HexToAddress(a))
	}
	return out
}

// Select makes an account the one the app shows: by its address, or a
// quantum-safe account's by its ID (WalletAccount.ID).
func (w *Wallet) Select(address string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	key := ""
	if addr, _, err := w.known(address); err == nil {
		key = addr.Hex()
	} else if a, ok := pqByKey(w.pqListIfOpen(), address); ok {
		key = pqID(a)
	} else {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.meta.Selected = key
	return w.saveMeta()
}

// Rename labels an account; an empty name clears the label.
func (w *Wallet) Rename(address, name string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	addr, _, err := w.known(address)
	if err != nil {
		// A quantum-safe account's name is kept with it (pq.sealed)
		a, ok := pqByKey(w.pqListIfOpen(), address)
		if !ok {
			return err
		}
		if name, err = cleanName(name); err != nil {
			return err
		}
		return w.renamePQ(pqID(a), name)
	}
	name, err = cleanName(name)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if name == "" {
		delete(w.meta.Names, addr.Hex())
	} else {
		w.meta.Names[addr.Hex()] = name
	}
	return w.saveMeta()
}

// maxOrder bounds the order SetOrder keeps, far past any wallet's accounts.
const maxOrder = 10000

// SetOrder keeps the order the user put the account groups and the
// accounts in, dragging them in the account switcher: groups by the app's
// keys for them (a phrase's id, "keys", "hardware:<wallet or device>",
// "watch"), accounts by address. Only the order is kept: what is in each
// group stays as it is. Addresses not in the wallet are left out; a
// quantum-safe account is kept by its ID.
func (w *Wallet) SetOrder(groups, accounts []string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	if len(groups) > maxOrder || len(accounts) > maxOrder {
		return errors.New("wallet: the order is too long")
	}
	gs := make([]string, 0, len(groups))
	for _, g := range groups {
		if g == "" || len(g) > 200 || !utf8.ValidString(g) {
			return errors.New("wallet: not a valid group")
		}
		gs = append(gs, g)
	}
	as := make([]string, 0, len(accounts))
	pqList := w.pqListIfOpen()
	for _, a := range accounts {
		if addr, _, err := w.known(a); err == nil {
			as = append(as, addr.Hex())
		} else if p, ok := pqByKey(pqList, a); ok {
			// By its ID, which outlasts its address being shown
			as = append(as, pqID(p))
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.meta.GroupOrder = gs
	w.meta.AccountOrder = as
	return w.saveMeta()
}

// AddWatchOnly follows an account whose key is on an offline signer, by its
// address: one typed (checksummed if mixed case) or scanned from the
// signer's screen.
func (w *Wallet) AddWatchOnly(name, address string) (WalletAccount, error) {
	if err := w.requireOpen(); err != nil {
		return WalletAccount{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return WalletAccount{}, err
	}
	addr, err := parseRecipient(address)
	if err != nil {
		return WalletAccount{}, err
	}
	if _, _, err := w.known(addr.Hex()); err == nil {
		return WalletAccount{}, ErrAccountExists
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	hex := addr.Hex()
	w.meta.Watch = append(w.meta.Watch, hex)
	if name != "" {
		w.meta.Names[hex] = name
	}
	// Nothing to lose: the key was never here
	w.meta.BackedUp[hex] = true
	w.meta.Selected = hex
	if err := w.saveMeta(); err != nil {
		w.meta.Watch = w.meta.Watch[:len(w.meta.Watch)-1]
		return WalletAccount{}, err
	}
	logging.Info("Added a watch-only account", "address", hex)
	return w.viewLocked(hex), nil
}

// RemoveWatchOnly stops following a watch-only account. It needs no
// password: the wallet holds nothing of it but its address.
func (w *Wallet) RemoveWatchOnly(address string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	addr, watch, err := w.known(address)
	if err != nil {
		return err
	}
	if !watch {
		return ErrUnknownAccount
	}
	hex := addr.Hex()
	w.mu.Lock()
	defer w.mu.Unlock()
	kept := w.meta.Watch[:0:0]
	for _, a := range w.meta.Watch {
		if a != hex {
			kept = append(kept, a)
		}
	}
	w.meta.Watch = kept
	delete(w.meta.Names, hex)
	delete(w.meta.BackedUp, hex)
	if w.meta.Selected == hex {
		w.meta.Selected = ""
	}
	return w.saveMeta()
}

// MarkBackedUp records that the user saved the account's backup.
func (w *Wallet) MarkBackedUp(address string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	acc, err := w.find(address)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.meta.BackedUp[acc.Address.Hex()] = true
	return w.saveMeta()
}

// added labels and selects an account just made or imported.
func (w *Wallet) added(acc wallet.Account, name string, backedUp bool) (WalletAccount, error) {
	addr := acc.Address.Hex()
	w.mu.Lock()
	defer w.mu.Unlock()
	if name != "" {
		w.meta.Names[addr] = name
	}
	if backedUp {
		w.meta.BackedUp[addr] = true
	} else {
		delete(w.meta.BackedUp, addr)
	}
	w.meta.Selected = addr
	if err := w.saveMeta(); err != nil {
		// The key is safely stored; only its label is lost
		logging.Warn("Failed to save the wallet's labels", "err", err)
	}
	return w.viewLocked(addr), nil
}

// Create makes a new key from the operating system's random source and
// stores it encrypted with the wallet password.
func (w *Wallet) Create(name, password string) (WalletAccount, error) {
	if err := w.requireOpen(); err != nil {
		return WalletAccount{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return WalletAccount{}, err
	}
	var acc wallet.Account
	err = w.underKeyMu(func() (err error) {
		acc, err = w.newAccount(password)
		return err
	})
	if err != nil {
		return WalletAccount{}, err
	}
	logging.Info("Created a wallet account", "address", acc.Address)
	return w.added(acc, name, false)
}

// newAccount makes a key under the wallet password. The caller holds
// w.keyMu.
func (w *Wallet) newAccount(password string) (wallet.Account, error) {
	if _, err := w.unlockVault(password); err != nil {
		return wallet.Account{}, err
	}
	return w.keys().NewAccount(password)
}

// ImportPrivateKey stores a raw secp256k1 private key, given as 64 hex
// digits, encrypted with the wallet password.
func (w *Wallet) ImportPrivateKey(name, privateKeyHex, password string) (WalletAccount, error) {
	if err := w.requireOpen(); err != nil {
		return WalletAccount{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return WalletAccount{}, err
	}
	raw := strings.TrimSpace(privateKeyHex)
	raw = strings.TrimPrefix(strings.TrimPrefix(raw, "0x"), "0X")
	if len(raw) != 64 {
		return WalletAccount{}, ErrBadPrivateKey
	}
	b, err := hex.DecodeString(raw)
	if err != nil {
		return WalletAccount{}, ErrBadPrivateKey
	}
	defer clear(b)
	// ToECDSA rejects zero and keys outside the curve's order
	priv, err := crypto.ToECDSA(b)
	if err != nil {
		return WalletAccount{}, ErrBadPrivateKey
	}
	defer zeroPrivateKey(priv)

	var acc wallet.Account
	err = w.underKeyMu(func() (err error) {
		if _, err := w.unlockVault(password); err != nil {
			return err
		}
		acc, err = w.keys().ImportECDSA(priv, password)
		return err
	})
	if errors.Is(err, keystore.ErrAccountAlreadyExists) {
		return WalletAccount{}, ErrAccountExists
	}
	if err != nil {
		return WalletAccount{}, err
	}
	logging.Info("Imported a private key into the wallet", "address", acc.Address)
	return w.added(acc, name, true)
}

// ImportKeyfile stores a key from a keystore file (as parallaxd,
// parallax-wallet and most EVM wallets export them), decrypted with
// filePassword and encrypted again under the wallet password.
func (w *Wallet) ImportKeyfile(name, keyJSON, filePassword, password string) (WalletAccount, error) {
	if err := w.requireOpen(); err != nil {
		return WalletAccount{}, err
	}
	name, err := cleanName(name)
	if err != nil {
		return WalletAccount{}, err
	}
	if len(keyJSON) > maxKeyfileBytes || !json.Valid([]byte(keyJSON)) {
		return WalletAccount{}, ErrBadKeyfile
	}
	if len(filePassword) > maxPasswordLen {
		return WalletAccount{}, ErrWrongFilePassword
	}
	var acc wallet.Account
	err = w.underKeyMu(func() (err error) {
		if _, err := w.unlockVault(password); err != nil {
			return err
		}
		acc, err = w.keys().Import([]byte(keyJSON), filePassword, password)
		return err
	})
	switch {
	case errors.Is(err, ErrWrongPassword), errors.Is(err, ErrNoPassword), errors.Is(err, ErrNeedsSetup):
		return WalletAccount{}, err
	case errors.Is(err, keystore.ErrAccountAlreadyExists):
		return WalletAccount{}, ErrAccountExists
	case errors.Is(err, keystore.ErrDecrypt):
		return WalletAccount{}, ErrWrongFilePassword
	case err != nil:
		// A file that parses as JSON but not as a key, or uses a cipher or
		// KDF the keystore doesn't know
		logging.Debug("Keystore file import failed", "err", err)
		return WalletAccount{}, ErrBadKeyfile
	}
	logging.Info("Imported a keystore file into the wallet", "address", acc.Address)
	return w.added(acc, name, true)
}

// Backup returns the account's keystore file, still encrypted with the
// wallet password, once the password proves to open it: a backup is only
// worth keeping if its owner can decrypt it. The file name is the
// keystore's own.
func (w *Wallet) Backup(address, password string) (WalletBackup, error) {
	if err := w.requireOpen(); err != nil {
		return WalletBackup{}, err
	}
	acc, err := w.find(address)
	if err != nil {
		return WalletBackup{}, err
	}
	if !hasKeyFile(acc) {
		// A phrase's account is backed up by the phrase
		return WalletBackup{}, ErrUnknownAccount
	}
	data, err := os.ReadFile(acc.URL.Path)
	if err != nil {
		return WalletBackup{}, err
	}
	if err := w.verify(data, password); err != nil {
		return WalletBackup{}, err
	}
	return WalletBackup{FileName: filepath.Base(acc.URL.Path), Keyfile: string(data)}, nil
}

// WalletBackup is an account's encrypted keystore file.
type WalletBackup struct {
	FileName string `json:"fileName"`
	Keyfile  string `json:"keyfile"`
}

// verify checks that password decrypts the keystore file data.
func (w *Wallet) verify(data []byte, password string) error {
	if len(password) > maxPasswordLen {
		return ErrWrongPassword
	}
	w.keyMu.Lock()
	defer w.keyMu.Unlock()
	key, err := keystore.DecryptKey(data, password)
	if key != nil && key.PrivateKey != nil {
		zeroPrivateKey(key.PrivateKey)
	}
	if errors.Is(err, keystore.ErrDecrypt) {
		return w.keyError(password)
	}
	return err
}

// Remove deletes the account's key file once the password proves the user
// holds it. Without a backup the account's funds are lost for good. A
// phrase's account has no file: it goes from the wallet once the password
// opens the phrase, which can make it again.
func (w *Wallet) Remove(address, password string) error {
	if err := w.requireOpen(); err != nil {
		return err
	}
	acc, err := w.find(address)
	if err != nil {
		return err
	}
	if isHardware(acc) {
		// Its key isn't here to prove anything with
		return w.RemoveHardware(acc.Address.Hex())
	}
	if len(password) > maxPasswordLen {
		return ErrWrongPassword
	}
	err = w.underKeyMu(func() error {
		if hasKeyFile(acc) {
			err := w.keys().Delete(acc, password)
			if errors.Is(err, keystore.ErrDecrypt) {
				err = w.keyError(password)
			}
			return err
		}
		key, err := w.signingKey(acc, password)
		if err == nil {
			zeroPrivateKey(key)
		}
		return err
	})
	if err != nil {
		return err
	}
	logging.Info("Removed a wallet account", "address", acc.Address)
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.meta.Names, acc.Address.Hex())
	delete(w.meta.BackedUp, acc.Address.Hex())
	delete(w.meta.SeedOf, acc.Address.Hex())
	if w.meta.Selected == acc.Address.Hex() {
		w.meta.Selected = ""
	}
	if err := w.saveMeta(); err != nil {
		logging.Warn("Failed to save the wallet's labels", "err", err)
	}
	return nil
}

// ---------------------------------------------------------------------------
// Balances and activity
// ---------------------------------------------------------------------------

// Summary reports one wallet account's balance and activity: the newest
// page of its history, and its transactions waiting in the pool.
func (w *Wallet) Summary(address string) (AddressView, error) {
	if err := w.requireOpen(); err != nil {
		return AddressView{}, err
	}
	addr, pqa, err := w.historyAccount(address)
	if err != nil {
		return AddressView{}, err
	}
	view, err := w.node.AddressSummary(addr.Hex())
	if err != nil {
		return view, err
	}
	flagCancels(w.cancels(), &view)
	if pqa != nil {
		w.decoratePQHistory(*pqa, view.Transactions)
		view.Pending = pqPending(*pqa, view.Pending)
	}
	return view, nil
}

// History reads a page of one wallet account's history, as q asks.
func (w *Wallet) History(q HistoryQuery) (HistoryPage, error) {
	if err := w.requireOpen(); err != nil {
		return HistoryPage{}, err
	}
	addr, pqa, err := w.historyAccount(q.Address)
	if err != nil {
		return HistoryPage{}, err
	}
	q.Address = addr.Hex()
	page, err := w.node.AccountHistory(q)
	if err == nil {
		flagHistory(w.cancels(), page.Transactions)
		if pqa != nil {
			w.decoratePQHistory(*pqa, page.Transactions)
		} else {
			for i := range page.Transactions {
				w.nameTokens(page.Transactions[i].Tokens)
			}
		}
	}
	return page, err
}

// FindTx finds transaction hash in one wallet account's history.
func (w *Wallet) FindTx(address, hash string) (HistoryFind, error) {
	if err := w.requireOpen(); err != nil {
		return HistoryFind{}, err
	}
	addr, pqa, err := w.historyAccount(address)
	if err != nil {
		return HistoryFind{}, err
	}
	found, err := w.node.FindHistoryTx(addr.Hex(), hash)
	if err == nil && found.Found {
		item := []HistoryTx{found.Item}
		flagHistory(w.cancels(), item)
		if pqa != nil {
			w.decoratePQHistory(*pqa, item)
		}
		found.Item = item[0]
	}
	return found, err
}

// ExportHistory writes one wallet account's history, as q asks, to path
// as CSV, its counterparties named from names. A quantum-safe account's
// is decorated as History's is: the calls of its payments a relay service
// or another contract submitted, its fee-reserve top-ups, and who paid an
// activation.
func (w *Wallet) ExportHistory(q HistoryQuery, path string, names map[string]string, progress func(done, total uint64)) (int, error) {
	if err := w.requireOpen(); err != nil {
		return 0, err
	}
	addr, pqa, err := w.historyAccount(q.Address)
	if err != nil {
		return 0, err
	}
	q.Address = addr.Hex()
	var decorate func([]HistoryTx)
	if pqa != nil {
		a := *pqa
		decorate = func(items []HistoryTx) { w.decoratePQHistory(a, items) }
	}
	return w.node.ExportHistory(q, path, names, progress, decorate)
}

// ---------------------------------------------------------------------------
// Sending
// ---------------------------------------------------------------------------

// SendQuote is what a send would cost, worked out by the node before the
// user confirms it. Amounts are decimal wei strings.
type SendQuote struct {
	From              string `json:"from"`
	To                string `json:"to"` // checksummed
	ValueWei          string `json:"valueWei"`
	GasPriceWei       string `json:"gasPriceWei"`       // the price the send will pay
	SuggestedPriceWei string `json:"suggestedPriceWei"` // the node's suggestion, for comparison
	GasLimit          uint64 `json:"gasLimit"`
	FeeWei            string `json:"feeWei"`   // gasLimit × gasPrice: the most the send can cost in fees
	TotalWei          string `json:"totalWei"` // value + fee
	BalanceWei        string `json:"balanceWei"`
	MaxValueWei       string `json:"maxValueWei"` // the most that can be sent at this fee
	Sufficient        bool   `json:"sufficient"`  // the balance covers the total
	ToContract        bool   `json:"toContract"`
	ToSelf            bool   `json:"toSelf"`
	ChainID           uint64 `json:"chainId"`
}

// SendRequest is a transfer the user reviewed and confirmed, with the
// password of the account it is sent from.
type SendRequest struct {
	From        string `json:"from"`
	To          string `json:"to"`
	ValueWei    string `json:"valueWei"`
	GasPriceWei string `json:"gasPriceWei"`
	GasLimit    uint64 `json:"gasLimit"`
	// PayFor is the payment request to the account it pays, if any
	// (docs/payment-requests-spec.md §13.1): the send must be exactly what
	// it asks, and moves it on once it's out
	PayFor *PayFor `json:"payFor,omitempty"`
	// Password is the wallet's, from the unlocked session (app.go), never
	// from the frontend
	Password string `json:"-"`
}

// SentTx is a transaction the node accepted into its pool. Unsure, for a
// quantum-safe account's speed-up or cancel: it was kept and cut off as
// it went out (ErrPQMayBeOut), so it may be out, with no Hash: it shows
// with the payment it's for, which the wallet follows.
type SentTx struct {
	Hash   string `json:"hash"`
	Nonce  uint64 `json:"nonce"`
	Unsure bool   `json:"unsure,omitempty"`
}

// nodeReady reports whether the node is in a state to send from: synced,
// with peers to relay to. A nonce or balance read mid-sync is stale, and a
// transaction no peer hears of goes nowhere.
func (w *Wallet) nodeReady() error {
	st := w.node.Status()
	switch {
	case !st.Running:
		return ErrNodeStopped
	case st.Peers == 0 && !st.DevChain:
		return ErrNoPeers
	case st.Syncing:
		return ErrNodeSyncing
	}
	return nil
}

// readyNode returns an in-process RPC client of the running node, once it
// is in a state to send from. Sending through the node's own API keeps
// every check eth_sendRawTransaction makes (replay protection, the fee cap,
// the pool's rules). The caller closes it.
func (w *Wallet) readyNode() (*client.Client, *big.Int, error) {
	stack, prl := w.node.Stack(), w.node.Parallax()
	if stack == nil || prl == nil {
		return nil, nil, ErrNodeStopped
	}
	if err := w.ready(); err != nil {
		return nil, nil, err
	}
	// The head state is missing until a snap sync has finished
	if _, err := prl.BlockChain().State(); err != nil {
		return nil, nil, ErrNodeSyncing
	}
	rpcClient, err := stack.Attach()
	if err != nil {
		return nil, nil, err
	}
	chainID := prl.BlockChain().Config().ChainID
	if chainID == nil || chainID.Sign() <= 0 {
		rpcClient.Close()
		return nil, nil, errors.New("wallet: the chain has no chain ID to sign for")
	}
	return client.NewClient(rpcClient), new(big.Int).Set(chainID), nil
}

// SuggestedPrice is the gas price in wei a send goes out at when the Send
// page's fee is left at Suggested: the node's suggestion (Quote's), or
// for a quantum-safe account the policy price (pqPrice, PQQuoteAt's).
func (w *Wallet) SuggestedPrice(quantumSafe bool) (string, error) {
	ec, _, err := w.readyNode()
	if err != nil {
		return "", err
	}
	defer ec.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var price *big.Int
	if quantumSafe {
		price, err = w.pqPrice(ctx, ec)
	} else {
		price, err = ec.SuggestGasPrice(ctx)
	}
	if err != nil {
		return "", fmt.Errorf("wallet: no fee suggestion: %w", err)
	}
	return price.String(), nil
}

// parseRecipient reads a recipient address. A mixed-case address must carry
// a valid EIP-55 checksum, which catches most typing mistakes; one all in
// lower or upper case has none to check.
func parseRecipient(s string) (util.Address, error) {
	s = strings.TrimSpace(s)
	if !util.IsHexAddress(s) || !strings.HasPrefix(s, "0x") && !strings.HasPrefix(s, "0X") {
		return util.Address{}, ErrBadRecipient
	}
	body := s[2:]
	if body != strings.ToLower(body) && body != strings.ToUpper(body) {
		if util.HexToAddress(s).Hex()[2:] != body {
			return util.Address{}, ErrBadChecksum
		}
	}
	addr := util.HexToAddress(s)
	if addr == (util.Address{}) {
		// Anything sent to the zero address is burnt
		return util.Address{}, ErrBadRecipient
	}
	return addr, nil
}

// parseWei reads a non-negative decimal wei amount.
func parseWei(s string, bad error) (*big.Int, error) {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 78 { // 2^256 has 78 digits
		return nil, bad
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return nil, bad
		}
	}
	v, ok := new(big.Int).SetString(s, 10)
	if !ok || v.BitLen() > 256 {
		return nil, bad
	}
	return v, nil
}

// Quote works out the gas, the fee and the totals of sending valueWei from
// one of the wallet's accounts to to, at gasPriceWei, or at the node's
// suggested price when it is empty.
func (w *Wallet) Quote(from, to, valueWei, gasPriceWei string) (SendQuote, error) {
	if err := w.requireOpen(); err != nil {
		return SendQuote{}, err
	}
	fromAddr, _, err := w.known(from)
	if err != nil {
		return SendQuote{}, err
	}
	acc := wallet.Account{Address: fromAddr}
	recipient, err := parseRecipient(to)
	if err != nil {
		return SendQuote{}, err
	}
	value, err := parseWei(valueWei, ErrBadAmount)
	if err != nil {
		return SendQuote{}, err
	}
	ec, chainID, err := w.readyNode()
	if err != nil {
		return SendQuote{}, err
	}
	defer ec.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	suggested, err := ec.SuggestGasPrice(ctx)
	if err != nil {
		return SendQuote{}, fmt.Errorf("wallet: no fee suggestion: %w", err)
	}
	price := suggested
	if strings.TrimSpace(gasPriceWei) != "" {
		if price, err = parseWei(gasPriceWei, ErrBadFee); err != nil {
			return SendQuote{}, err
		}
		// A custom fee may pay more, never less. Below the suggestion a
		// transaction can wait in pools indefinitely, and while it waits
		// every later send from the account queues behind its nonce
		if price.Cmp(suggested) < 0 {
			return SendQuote{}, ErrFeeTooLow
		}
	}
	if price.Sign() <= 0 {
		return SendQuote{}, ErrBadFee
	}
	balance, err := ec.PendingBalanceAt(ctx, acc.Address)
	if err != nil {
		return SendQuote{}, err
	}
	code, err := ec.PendingCodeAt(ctx, recipient)
	if err != nil {
		return SendQuote{}, err
	}

	// A plain transfer costs exactly the intrinsic gas; a contract runs
	// code on receipt, which the node measures. One of the wallet's own
	// quantum-safe accounts is a contract even before it's deployed: it
	// gets a contract's gas whatever its code now (spec §16.6)
	gas := chainparams.TxGas
	ownPQ := w.isOwnPQ(recipient)
	if len(code) > 0 || ownPQ {
		msg := parallax.CallMsg{From: acc.Address, To: &recipient, Value: value, GasPrice: price}
		if gas, err = ec.EstimateGas(ctx, msg); err != nil {
			return SendQuote{}, fmt.Errorf("wallet: the recipient contract would reject this transfer: %w", err)
		}
		if ownPQ && gas < pqReceiveGas {
			gas = pqReceiveGas
		}
	}

	fee := new(big.Int).Mul(price, new(big.Int).SetUint64(gas))
	total := new(big.Int).Add(value, fee)
	maxValue := new(big.Int).Sub(balance, fee)
	if maxValue.Sign() < 0 {
		maxValue.SetInt64(0)
	}
	return SendQuote{
		From:              acc.Address.Hex(),
		To:                recipient.Hex(),
		ValueWei:          value.String(),
		GasPriceWei:       price.String(),
		SuggestedPriceWei: suggested.String(),
		GasLimit:          gas,
		FeeWei:            fee.String(),
		TotalWei:          total.String(),
		BalanceWei:        balance.String(),
		MaxValueWei:       maxValue.String(),
		Sufficient:        balance.Cmp(total) >= 0,
		// One of its own quantum-safe accounts is the user's own, named as
		// such in the review, and anyone's is a quantum-safe account, badged
		// so: neither is a contract to be warned of
		ToContract: len(code) > 0 && !ownPQ && !w.node.isPQAccountCode(code, chainID),
		ToSelf:     recipient == acc.Address,
		ChainID:    chainID.Uint64(),
	}, nil
}

// Send signs the transfer the user confirmed and hands it to the node,
// which checks it as it would any eth_sendRawTransaction and relays it to
// its peers. Every field is checked again here: the frontend's word is
// not taken for any of them. The key is decrypted for this one signature.
func (w *Wallet) Send(req SendRequest) (SentTx, error) {
	if err := w.requireOpen(); err != nil {
		return SentTx{}, err
	}
	acc, err := w.find(req.From)
	if err != nil {
		if _, watch, _ := w.known(req.From); watch {
			return SentTx{}, ErrWatchOnly
		}
		return SentTx{}, err
	}
	recipient, err := parseRecipient(req.To)
	if err != nil {
		return SentTx{}, err
	}
	value, err := parseWei(req.ValueWei, ErrBadAmount)
	if err != nil {
		return SentTx{}, err
	}
	if err := w.checkPayFor(req.PayFor, recipient, value); err != nil {
		return SentTx{}, err
	}
	price, err := parseWei(req.GasPriceWei, ErrBadFee)
	if err != nil || price.Sign() <= 0 {
		return SentTx{}, ErrBadFee
	}
	if len(req.Password) > maxPasswordLen {
		return SentTx{}, ErrWrongPassword
	}
	prl := w.node.Parallax()
	if prl == nil {
		return SentTx{}, ErrNodeStopped
	}
	head := prl.BlockChain().CurrentBlock()
	if req.GasLimit < chainparams.TxGas || head == nil || req.GasLimit > head.GasLimit() {
		return SentTx{}, ErrBadFee
	}
	// The node takes its own transactions below the pool's price floor, but
	// its peers don't: such a send would never leave this computer
	if price.Cmp(prl.TxPool().GasPrice()) < 0 {
		return SentTx{}, ErrFeeTooLow
	}

	ec, chainID, err := w.readyNode()
	if err != nil {
		return SentTx{}, err
	}
	defer ec.Close()

	// One send at a time, from reading the nonce to the pool taking the
	// transaction, so two sends never take the same nonce
	w.keyMu.Lock()
	defer w.keyMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	balance, err := ec.PendingBalanceAt(ctx, acc.Address)
	if err != nil {
		return SentTx{}, err
	}
	fee := new(big.Int).Mul(price, new(big.Int).SetUint64(req.GasLimit))
	if balance.Cmp(new(big.Int).Add(value, fee)) < 0 {
		return SentTx{}, ErrInsufficientFee
	}
	nonce, err := ec.PendingNonceAt(ctx, acc.Address)
	if err != nil {
		return SentTx{}, err
	}
	// The recipient's code is read again: one that became a contract since
	// the quote (or an assistant's proposal) would run out of the gas
	// quoted for a plain transfer, and the send would fail and cost its fee
	code, err := ec.PendingCodeAt(ctx, recipient)
	if err != nil {
		return SentTx{}, err
	}
	if len(code) > 0 {
		msg := parallax.CallMsg{From: acc.Address, To: &recipient, Value: value, GasPrice: price}
		need, err := ec.EstimateGas(ctx, msg)
		if err != nil {
			return SentTx{}, fmt.Errorf("wallet: the recipient contract would reject this transfer: %w", err)
		}
		if req.GasLimit < need {
			return SentTx{}, ErrRequote
		}
	}

	tx := types.NewTransaction(nonce, recipient, value, req.GasLimit, price, nil)
	signed, err := w.sign(acc, req.Password, tx, chainID)
	if err != nil {
		return SentTx{}, err
	}
	// A hardware wallet may have waited on the user longer than the reads
	// were given
	ctx, cancel = context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := ec.SendTransaction(ctx, signed); err != nil {
		return SentTx{}, fmt.Errorf("wallet: the node refused the transaction: %w", err)
	}
	logging.Info("Sent a wallet transaction", "hash", signed.Hash(), "from", acc.Address, "to", recipient, "nonce", nonce)
	w.markPaySent(req.PayFor, signed.Hash().Hex(), acc.Address)
	return SentTx{Hash: signed.Hash().Hex(), Nonce: nonce}, nil
}

// sign signs tx for chainID with the account's key, decrypted for this one
// signature, or on the hardware wallet that holds it once the user confirms
// there, and checks the result. The caller holds w.keyMu.
func (w *Wallet) sign(acc wallet.Account, password string, tx *types.Transaction, chainID *big.Int) (*types.Transaction, error) {
	var signed *types.Transaction
	if isHardware(acc) {
		var err error
		if signed, err = w.signHardware(acc, tx, chainID); err != nil {
			return nil, err
		}
	} else {
		key, err := w.signingKey(acc, password)
		if err != nil {
			return nil, err
		}
		signed, err = types.SignTx(tx, types.LatestSignerForChainID(chainID), key)
		zeroPrivateKey(key)
		if err != nil {
			return nil, err
		}
	}
	// Belt and braces: the signature must be replay-protected for this
	// chain and recover to the account it was meant to come from
	if !signed.Protected() || signed.ChainId().Cmp(chainID) != 0 {
		return nil, errors.New("wallet: the signature is not bound to this chain")
	}
	if sender, err := types.Sender(types.LatestSignerForChainID(chainID), signed); err != nil || sender != acc.Address {
		return nil, errors.New("wallet: the signature does not match the account")
	}
	return signed, nil
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func checkPassword(p string) error {
	switch n := utf8.RuneCountInString(p); {
	case len(p) > maxPasswordLen:
		return ErrLongPassword
	case n < minPasswordLen:
		return ErrWeakPassword
	}
	return nil
}

// cleanName trims an account label and refuses one too long or holding
// control characters.
func cleanName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if utf8.RuneCountInString(name) > maxNameLen || !utf8.ValidString(name) {
		return "", errors.New("wallet: the name is too long")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("wallet: the name has a control character")
		}
	}
	return name, nil
}

// zeroPrivateKey overwrites a private key's scalar in memory, as the
// keystore does with the keys it decrypts.
func zeroPrivateKey(k *ecdsa.PrivateKey) {
	if k == nil || k.D == nil {
		return
	}
	b := k.D.Bits()
	for i := range b {
		b[i] = 0
	}
}
