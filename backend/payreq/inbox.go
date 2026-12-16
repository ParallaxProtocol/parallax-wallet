// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

// Inbox keys and the announcements that bind them to accounts (spec §5,
// §6). An inbox key is a Nostr identity; the announcement is the
// account's signature over a statement naming it, so anyone can check
// that requests to and from the inbox speak for the account.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strconv"
	"strings"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/wallet"
	"github.com/btcsuite/btcd/btcec/v2"
)

// Inbox derivation kinds (spec §5.1), the info's kind field.
const (
	InboxKindKey = "key" // keystore: the account's private key
	InboxKindHW  = "hw"  // hardware: the device's signature over §5.2's text
	InboxKindPQ  = "pq"  // quantum-safe: the phrase's BIP-39 seed
)

// Proof types (spec §6.2).
const (
	ProofECDSA = "ecdsa"
	ProofPQ    = "pq"
)

// AnnouncementVersion is the content's "v" (spec §6.3).
const AnnouncementVersion = 1

// MaxPoW bounds an announced difficulty: an event id has 256 bits.
const MaxPoW = 256

// inboxSalt is the HKDF salt of every inbox derivation (spec §5.1).
const inboxSalt = "parallax-payreq/v1"

var (
	ErrInboxIKM       = errors.New("payreq: wrong length of inbox key material")
	ErrInboxDerive    = errors.New("payreq: no valid inbox key from this material")
	ErrHardwareSig    = errors.New("payreq: the device's signature isn't the account's")
	ErrStatement      = errors.New("payreq: malformed inbox statement")
	ErrProof          = errors.New("payreq: malformed inbox proof")
	ErrProofInvalid   = errors.New("payreq: the inbox proof isn't the account's")
	ErrNoChainState   = errors.New("payreq: a quantum-safe proof needs the account's chain state")
	ErrAnnouncement   = errors.New("payreq: malformed inbox announcement")
	ErrAnnounceSigner = errors.New("payreq: the announcement isn't signed by the inbox it names")
	ErrAnnounceTarget = errors.New("payreq: the announcement is for another account or chain")
)

// inboxHKDF is HKDF-SHA256 with the inbox salt; a test replaces it to
// reach the counter's retry.
var inboxHKDF = func(ikm []byte, info string) ([]byte, error) {
	return hkdf.Key(sha256.New, ikm, []byte(inboxSalt), info, 32)
}

// deriveInbox is §5.1: HKDF over the material, with the info's counter
// raised until the output is a valid scalar (not 0, below n).
func deriveInbox(kind string, ikm []byte, chain uint64, account util.Address) (*btcec.PrivateKey, error) {
	prefix := "inbox/" + kind + "/" + strconv.FormatUint(chain, 10) + "/" + strings.ToLower(account.Hex())
	for ctr := 0; ctr < 256; ctr++ {
		okm, err := inboxHKDF(ikm, prefix+string([]byte{byte(ctr)}))
		if err != nil {
			return nil, err
		}
		key, err := ParsePrivateKey(okm)
		clear(okm)
		if err == nil {
			return key, nil
		}
	}
	return nil, ErrInboxDerive
}

// InboxKeyFromKey derives a keystore account's inbox from its private key
// (kind "key"). The account is the key's own address, so the two can't
// disagree.
func InboxKeyFromKey(chain uint64, key *ecdsa.PrivateKey) (*btcec.PrivateKey, error) {
	ikm := crypto.FromECDSA(key)
	defer clear(ikm)
	if len(ikm) != 32 {
		return nil, ErrInboxIKM
	}
	return deriveInbox(InboxKindKey, ikm, chain, crypto.PubkeyToAddress(key.PublicKey))
}

// HardwareDerivationText is what a hardware account signs to derive its
// inbox (spec §5.2): lines joined by "\n", no trailing newline.
func HardwareDerivationText(chain uint64, account util.Address) string {
	return "Parallax payment inbox key\n" +
		"Chain: " + strconv.FormatUint(chain, 10) + "\n" +
		"Account: " + account.Hex() + "\n" +
		"Sign this only in Parallax Wallet."
}

// InboxKeyFromHardware derives a hardware account's inbox (kind "hw") from
// the device's personal_sign signature over HardwareDerivationText. The
// signature is first put in one form (v of 27 or 28, low s), so devices
// and libraries that write v as 0 or 1 still give the same inbox, and must
// recover to the account: a signature from another account would give an
// inbox the announcement couldn't prove.
func InboxKeyFromHardware(chain uint64, account util.Address, sig []byte) (*btcec.PrivateKey, error) {
	if len(sig) != pq.ECDSASigLen {
		return nil, ErrInboxIKM
	}
	norm, err := pq.NormalizeECDSA(sig)
	if err != nil {
		return nil, ErrHardwareSig
	}
	defer clear(norm)
	digest := textDigest(HardwareDerivationText(chain, account))
	if got, err := pq.RecoverECDSA(digest, norm); err != nil || got != account {
		return nil, ErrHardwareSig
	}
	return deriveInbox(InboxKindHW, norm, chain, account)
}

// InboxKeyFromSeed derives a quantum-safe account's inbox (kind "pq") from
// its phrase's 64-byte BIP-39 seed (pq.SeedFromMnemonic). Key generations
// don't enter it, so rotate() keeps the inbox.
func InboxKeyFromSeed(chain uint64, account util.Address, seed []byte) (*btcec.PrivateKey, error) {
	if len(seed) != 64 {
		return nil, ErrInboxIKM
	}
	return deriveInbox(InboxKindPQ, seed, chain, account)
}

func textDigest(text string) [32]byte {
	return [32]byte(wallet.TextHash([]byte(text)))
}

// Statement is what an account signs to announce its inbox (spec §6.1).
type Statement struct {
	Chain   uint64
	Account util.Address
	Inbox   string // x-only public key, 64 lowercase hex
	Open    bool
	Issued  uint64 // unix seconds
}

const (
	stmtTitle   = "Parallax payment inbox"
	stmtChain   = "Chain: "
	stmtAccount = "Account: "
	stmtInbox   = "Inbox: "
	stmtStatus  = "Status: "
	stmtIssued  = "Issued: "
)

// String is the statement's exact text.
func (s *Statement) String() string {
	status := "closed"
	if s.Open {
		status = "open"
	}
	return stmtTitle + "\n" +
		stmtChain + strconv.FormatUint(s.Chain, 10) + "\n" +
		stmtAccount + s.Account.Hex() + "\n" +
		stmtInbox + s.Inbox + "\n" +
		stmtStatus + status + "\n" +
		stmtIssued + strconv.FormatUint(s.Issued, 10)
}

// Digest is D, the EIP-191 hash the account signs. Its \x19E prefix keeps
// it apart from every EIP-712 intent digest (\x19\x01).
func (s *Statement) Digest() [32]byte {
	return textDigest(s.String())
}

// ParseStatement reads a statement's text strictly: the six lines in
// order, an EIP-55 address, a valid inbox key, canonical decimals and no
// trailing newline. Anything else is refused rather than read loosely,
// since the text is what was signed.
func ParseStatement(text string) (*Statement, error) {
	lines := strings.Split(text, "\n")
	if len(lines) != 6 || lines[0] != stmtTitle {
		return nil, ErrStatement
	}
	field := func(line, prefix string) (string, bool) {
		return strings.CutPrefix(line, prefix)
	}
	var s Statement
	v, ok := field(lines[1], stmtChain)
	if !ok {
		return nil, ErrStatement
	}
	chain, ok := parseDecimal(v)
	if !ok || chain == 0 {
		return nil, ErrStatement
	}
	s.Chain = chain
	if v, ok = field(lines[2], stmtAccount); !ok || !util.IsHexAddress(v) {
		return nil, ErrStatement
	}
	s.Account = util.HexToAddress(v)
	if s.Account.Hex() != v {
		return nil, ErrStatement
	}
	if v, ok = field(lines[3], stmtInbox); !ok {
		return nil, ErrStatement
	}
	if _, err := ParsePublicKey(v); err != nil {
		return nil, ErrStatement
	}
	s.Inbox = v
	switch lines[4] {
	case stmtStatus + "open":
		s.Open = true
	case stmtStatus + "closed":
	default:
		return nil, ErrStatement
	}
	if v, ok = field(lines[5], stmtIssued); !ok {
		return nil, ErrStatement
	}
	if s.Issued, ok = parseDecimal(v); !ok {
		return nil, ErrStatement
	}
	return &s, nil
}

// parseDecimal reads a uint64 written canonically: digits only, no
// leading zero but in "0" itself.
func parseDecimal(s string) (uint64, bool) {
	if s == "" || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(s, 10, 64)
	return n, err == nil
}

// Proof is an account's signature over a statement's digest (spec §6.2).
// An ECDSA proof uses Sig alone; a quantum-safe proof the rest, with
// ECDSASig nil when the account's ECDSA leg is off.
type Proof struct {
	Type string

	Sig []byte // ecdsa: r ‖ s ‖ v

	Verifier      util.Address // pq: the keys the account was created with
	PQKey         []byte
	ECDSASigner   util.Address
	KeyGeneration *big.Int
	SLHSig        []byte
	ECDSASig      []byte
}

// NewECDSAProof is a keystore or hardware account's proof from its
// signature over D, kept as v ∈ {27, 28} with a low s.
func NewECDSAProof(sig []byte) (*Proof, error) {
	norm, err := pq.NormalizeECDSA(sig)
	if err != nil {
		return nil, ErrProof
	}
	return &Proof{Type: ProofECDSA, Sig: norm}, nil
}

// SignECDSAProof signs a statement with a keystore account's key.
func SignECDSAProof(s *Statement, key *ecdsa.PrivateKey) (*Proof, error) {
	d := s.Digest()
	sig, err := crypto.Sign(d[:], key)
	if err != nil {
		return nil, err
	}
	return NewECDSAProof(sig)
}

// NewPQProof is a quantum-safe account's proof: the keys it was created
// with (what a verifier predicts its address from while it has no code),
// the SLH-DSA signature over D, and the ECDSA leg's, nil when the leg is
// off.
func NewPQProof(keys *pq.Signer, slhSig, ecdsaSig []byte) (*Proof, error) {
	if keys == nil || len(slhSig) != pq.SLHSignatureLen {
		return nil, ErrProof
	}
	p := &Proof{
		Type: ProofPQ, Verifier: keys.Verifier, PQKey: bytes.Clone(keys.PQKey),
		ECDSASigner: keys.ECDSASigner, KeyGeneration: new(big.Int), SLHSig: bytes.Clone(slhSig),
	}
	if keys.KeyGeneration != nil {
		p.KeyGeneration.Set(keys.KeyGeneration)
	}
	if ecdsaSig != nil {
		norm, err := pq.NormalizeECDSA(ecdsaSig)
		if err != nil {
			return nil, ErrProof
		}
		p.ECDSASig = norm
	}
	return p, nil
}

type ecdsaProofJSON struct {
	Type string `json:"type"`
	Sig  string `json:"sig"`
}

type pqProofJSON struct {
	Type          string  `json:"type"`
	Verifier      string  `json:"verifier"`
	PQKey         string  `json:"pqKey"`
	ECDSASigner   string  `json:"ecdsaSigner"`
	KeyGeneration string  `json:"keyGeneration"`
	SLHSig        string  `json:"slhSig"`
	ECDSASig      *string `json:"ecdsaSig"`
}

// MarshalJSON writes the proof in spec §6.2's form.
func (p Proof) MarshalJSON() ([]byte, error) {
	switch p.Type {
	case ProofECDSA:
		return json.Marshal(ecdsaProofJSON{Type: p.Type, Sig: hex0x(p.Sig)})
	case ProofPQ:
		gen := "0"
		if p.KeyGeneration != nil {
			gen = p.KeyGeneration.String()
		}
		w := pqProofJSON{
			Type: p.Type, Verifier: p.Verifier.Hex(), PQKey: hex0x(p.PQKey),
			ECDSASigner: p.ECDSASigner.Hex(), KeyGeneration: gen,
			SLHSig: base64.StdEncoding.EncodeToString(p.SLHSig),
		}
		if p.ECDSASig != nil {
			s := hex0x(p.ECDSASig)
			w.ECDSASig = &s
		}
		return json.Marshal(w)
	}
	return nil, ErrProof
}

// UnmarshalJSON reads a proof strictly: a known type, its fields only,
// each in its one encoding.
func (p *Proof) UnmarshalJSON(data []byte) error {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return ErrProof
	}
	var out Proof
	switch head.Type {
	case ProofECDSA:
		var w ecdsaProofJSON
		if err := strictJSON(data, &w); err != nil {
			return ErrProof
		}
		sig, ok := parseHex0x(w.Sig)
		if !ok || len(sig) != pq.ECDSASigLen {
			return ErrProof
		}
		out = Proof{Type: ProofECDSA, Sig: sig}
	case ProofPQ:
		var w pqProofJSON
		if err := strictJSON(data, &w); err != nil {
			return ErrProof
		}
		key, ok := parseHex0x(w.PQKey)
		if !ok || !util.IsHexAddress(w.Verifier) || !util.IsHexAddress(w.ECDSASigner) ||
			!strings.HasPrefix(w.Verifier, "0x") || !strings.HasPrefix(w.ECDSASigner, "0x") {
			return ErrProof
		}
		gen, ok := parseUint256(w.KeyGeneration)
		if !ok {
			return ErrProof
		}
		slh, err := base64.StdEncoding.Strict().DecodeString(w.SLHSig)
		if err != nil || len(slh) != pq.SLHSignatureLen {
			return ErrProof
		}
		out = Proof{
			Type: ProofPQ, Verifier: util.HexToAddress(w.Verifier), PQKey: key,
			ECDSASigner: util.HexToAddress(w.ECDSASigner), KeyGeneration: gen, SLHSig: slh,
		}
		if w.ECDSASig != nil {
			sig, ok := parseHex0x(*w.ECDSASig)
			if !ok || len(sig) != pq.ECDSASigLen {
				return ErrProof
			}
			out.ECDSASig = sig
		}
	default:
		return ErrProof
	}
	*p = out
	return nil
}

func strictJSON(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return ErrProof
	}
	return nil
}

func hex0x(b []byte) string { return "0x" + hex.EncodeToString(b) }

// parseHex0x reads "0x" and an even number of hex digits, either case.
func parseHex0x(s string) ([]byte, bool) {
	rest, ok := strings.CutPrefix(s, "0x")
	if !ok {
		return nil, false
	}
	b, err := hex.DecodeString(rest)
	return b, err == nil
}

var maxUint256 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))

// parseUint256 reads a canonical decimal uint256.
func parseUint256(s string) (*big.Int, bool) {
	if s == "" || len(s) > 78 || (len(s) > 1 && s[0] == '0') {
		return nil, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return nil, false
		}
	}
	n, ok := new(big.Int).SetString(s, 10)
	if !ok || n.Cmp(maxUint256) > 0 {
		return nil, false
	}
	return n, true
}

// AccountState is what checking a quantum-safe proof reads of the
// account's chain, from the checking wallet's own node at its latest
// block. The package can't reach a node itself.
type AccountState interface {
	// Code is the account's code (eth_getCode); empty when it has none.
	Code(ctx context.Context, account util.Address) ([]byte, error)
	// Signer is the account's signer() view: its current keys.
	Signer(ctx context.Context, account util.Address) (*pq.Signer, error)
}

// Checker checks proofs and picks announcements for one chain's accounts.
type Checker struct {
	// State is the chain's account state. Without it only ECDSA proofs
	// can be checked.
	State AccountState
	// Deployments are the quantum-safe account deployments
	// (pq.Deployments) an account without code is predicted from.
	// Entries for other chains are skipped.
	Deployments []pq.Deployment
}

// VerifyProof checks that p is the statement's account's signature over
// its digest (spec §6.2). ErrProofInvalid means the proof is wrong; any
// other error is the chain state's and says nothing of the proof.
func (c *Checker) VerifyProof(ctx context.Context, s *Statement, p *Proof) error {
	d := s.Digest()
	switch p.Type {
	case ProofECDSA:
		if !recoversTo(d, p.Sig, s.Account) {
			return ErrProofInvalid
		}
		return nil
	case ProofPQ:
		keys, err := c.effectiveKeys(ctx, s, p)
		if err != nil {
			return err
		}
		if !pq.VerifySLH(keys.PQKey, d, p.SLHSig) {
			return ErrProofInvalid
		}
		if keys.ECDSASigner != (util.Address{}) && !recoversTo(d, p.ECDSASig, keys.ECDSASigner) {
			return ErrProofInvalid
		}
		return nil
	}
	return ErrProof
}

// recoversTo reports whether sig is want's over d. v may be 0, 1, 27 or
// 28 and s high or low: the form doesn't change who signed.
func recoversTo(d [32]byte, sig []byte, want util.Address) bool {
	norm, err := pq.NormalizeECDSA(sig)
	if err != nil {
		return false
	}
	got, err := pq.RecoverECDSA(d, norm)
	return err == nil && got == want
}

// effectiveKeys are the keys a quantum-safe proof is checked under. An
// account with code answers signer(), and the proof's own key fields are
// ignored, since after rotate() they no longer match the address. One
// without code is taken at the proof's keys only if a deployment on the
// statement's chain predicts the account from them.
func (c *Checker) effectiveKeys(ctx context.Context, s *Statement, p *Proof) (*pq.Signer, error) {
	if c.State == nil {
		return nil, ErrNoChainState
	}
	code, err := c.State.Code(ctx, s.Account)
	if err != nil {
		return nil, err
	}
	if len(code) > 0 {
		keys, err := c.State.Signer(ctx, s.Account)
		if err != nil {
			return nil, err
		}
		if keys == nil {
			return nil, ErrProofInvalid
		}
		return keys, nil
	}
	if p.KeyGeneration == nil {
		return nil, ErrProofInvalid
	}
	for i := range c.Deployments {
		e := &c.Deployments[i]
		if e.ChainID != s.Chain || e.Verifier != p.Verifier {
			continue
		}
		addr, err := e.Predict(p.PQKey, p.ECDSASigner, p.KeyGeneration)
		if err == nil && addr == s.Account {
			return &pq.Signer{
				Verifier: p.Verifier, PQKey: p.PQKey,
				ECDSASigner: p.ECDSASigner, KeyGeneration: p.KeyGeneration,
			}, nil
		}
	}
	return nil, ErrProofInvalid
}

// Announcement is an inbox announcement's content (spec §6.3). PoW, the
// difficulty the inbox wants on gift wraps, is outside the statement, so
// the inbox can change it without asking the account to sign again.
type Announcement struct {
	Statement Statement
	Proof     Proof
	PoW       int

	// Event is the event it was read from; ParseAnnouncement sets it.
	Event Event `json:"-"`
}

type announcementJSON struct {
	V         int             `json:"v"`
	Statement string          `json:"statement"`
	Proof     json.RawMessage `json:"proof"`
	PoW       int             `json:"pow"`
}

// AnnouncementTag is the announcement's d tag: "<chain>:<lowercase
// address>", what a lookup queries by.
func AnnouncementTag(chain uint64, account util.Address) string {
	return strconv.FormatUint(chain, 10) + ":" + strings.ToLower(account.Hex())
}

// AnnouncementFilter is the relay query for an account's announcements
// (spec §6.4).
func AnnouncementFilter(chain uint64, account util.Address) map[string]any {
	return map[string]any{
		"kinds": []int{KindAnnouncement},
		"#d":    []string{AnnouncementTag(chain, account)},
	}
}

// NewAnnouncement builds and signs the announcement event, signed by the
// inbox key the statement names.
func NewAnnouncement(inbox *btcec.PrivateKey, s *Statement, p *Proof, pow int, createdAt int64) (Event, error) {
	if PublicKeyHex(inbox) != s.Inbox {
		return Event{}, ErrAnnounceSigner
	}
	if pow < 0 || pow > MaxPoW {
		return Event{}, ErrAnnouncement
	}
	proof, err := json.Marshal(p)
	if err != nil {
		return Event{}, err
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(announcementJSON{V: AnnouncementVersion, Statement: s.String(), Proof: proof, PoW: pow}); err != nil {
		return Event{}, err
	}
	e := Event{
		CreatedAt: createdAt,
		Kind:      KindAnnouncement,
		Tags:      [][]string{{"d", AnnouncementTag(s.Chain, s.Account)}},
		Content:   strings.TrimSuffix(buf.String(), "\n"),
	}
	if err := e.Sign(inbox); err != nil {
		return Event{}, err
	}
	return e, nil
}

// ParseAnnouncement reads an announcement event and checks all but its
// proof: kind, event signature, content, the statement's format, that
// the event's pubkey is the statement's inbox, and that its d tag names
// the statement's account. The proof is checked with Checker.VerifyProof.
func ParseAnnouncement(e *Event) (*Announcement, error) {
	if e.Kind != KindAnnouncement {
		return nil, ErrAnnouncement
	}
	if err := e.Verify(); err != nil {
		return nil, err
	}
	var w announcementJSON
	dec := json.NewDecoder(strings.NewReader(e.Content))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&w); err != nil || dec.More() {
		return nil, ErrAnnouncement
	}
	if w.V != AnnouncementVersion || w.PoW < 0 || w.PoW > MaxPoW {
		return nil, ErrAnnouncement
	}
	s, err := ParseStatement(w.Statement)
	if err != nil {
		return nil, err
	}
	if e.PubKey != s.Inbox {
		return nil, ErrAnnounceSigner
	}
	if !hasTag(e, "d", AnnouncementTag(s.Chain, s.Account)) {
		return nil, ErrAnnounceTarget
	}
	var p Proof
	if err := json.Unmarshal(w.Proof, &p); err != nil {
		return nil, ErrProof
	}
	return &Announcement{Statement: *s, Proof: p, PoW: w.PoW, Event: *e}, nil
}

// hasTag reports whether the event's first tag named name has value v.
func hasTag(e *Event, name, v string) bool {
	for _, t := range e.Tags {
		if len(t) >= 2 && t[0] == name {
			return t[1] == v
		}
	}
	return false
}

// Lookup gives the account's inbox from the events its relays returned
// (spec §6.4): Latest's announcement, or nil when there is none or it is
// closed, so the account has no inbox.
func (c *Checker) Lookup(ctx context.Context, chain uint64, account util.Address, events []Event) (*Announcement, error) {
	a, err := c.Latest(ctx, chain, account, events)
	if err != nil || a == nil || !a.Statement.Open {
		return nil, err
	}
	return a, nil
}

// Latest picks an account's announcement, open or closed, from the
// events its relays returned (spec §6.4): those with a bad signature,
// another inbox's pubkey, another chain or account, a malformed statement
// or an invalid proof are discarded, and of the rest the greatest Issued
// wins. It gives nil when none is left. An error is only the chain
// state's, so a node that fails doesn't make a live inbox look absent.
//
// Ties on Issued, which only the account's own signer can make, go to a
// closed statement first, so a doubtful inbox isn't written to, then to
// the later created_at and the smaller id, so every wallet picks the same.
func (c *Checker) Latest(ctx context.Context, chain uint64, account util.Address, events []Event) (*Announcement, error) {
	var cands []*Announcement
	for i := range events {
		a, err := ParseAnnouncement(&events[i])
		if err != nil || a.Statement.Chain != chain || a.Statement.Account != account {
			continue
		}
		cands = append(cands, a)
	}
	sort.SliceStable(cands, func(i, j int) bool {
		a, b := cands[i], cands[j]
		if a.Statement.Issued != b.Statement.Issued {
			return a.Statement.Issued > b.Statement.Issued
		}
		if a.Statement.Open != b.Statement.Open {
			return !a.Statement.Open
		}
		if a.Event.CreatedAt != b.Event.CreatedAt {
			return a.Event.CreatedAt > b.Event.CreatedAt
		}
		return a.Event.ID < b.Event.ID
	})
	// Every candidate is for the same account, so its state is read once.
	cc := *c
	if c.State != nil {
		cc.State = &stateOnce{AccountState: c.State}
	}
	// Checking proofs newest first stops at the first valid one: an SLH-DSA
	// verification isn't free, and older statements can't win anyway.
	for _, a := range cands {
		err := cc.VerifyProof(ctx, &a.Statement, &a.Proof)
		switch {
		case err == nil:
			return a, nil
		case errors.Is(err, ErrProofInvalid), errors.Is(err, ErrProof):
			continue
		default:
			return nil, fmt.Errorf("payreq: reading %s: %w", account.Hex(), err)
		}
	}
	return nil, nil
}

// stateOnce remembers an account's code and signer() for one lookup.
type stateOnce struct {
	AccountState
	code      []byte
	codeRead  bool
	signer    *pq.Signer
	signerSet bool
}

func (s *stateOnce) Code(ctx context.Context, account util.Address) ([]byte, error) {
	if !s.codeRead {
		code, err := s.AccountState.Code(ctx, account)
		if err != nil {
			return nil, err
		}
		s.code, s.codeRead = code, true
	}
	return s.code, nil
}

func (s *stateOnce) Signer(ctx context.Context, account util.Address) (*pq.Signer, error) {
	if !s.signerSet {
		keys, err := s.AccountState.Signer(ctx, account)
		if err != nil {
			return nil, err
		}
		s.signer, s.signerSet = keys, true
	}
	return s.signer, nil
}
