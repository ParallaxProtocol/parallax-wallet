// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package payreq

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"

	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/btcsuite/btcd/btcec/v2"
)

const testChain = 2110

func testECDSAKey(t *testing.T, b byte) *ecdsa.PrivateKey {
	t.Helper()
	key, err := crypto.ToECDSA(bytes.Repeat([]byte{b}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func testInbox(t *testing.T, b byte) *btcec.PrivateKey {
	t.Helper()
	key, err := ParsePrivateKey(bytes.Repeat([]byte{b}, 32))
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func privHex(k *btcec.PrivateKey) string {
	b := k.Key.Bytes()
	return hex.EncodeToString(b[:])
}

// TestInboxDerivationVectors pins §5.1's output for each kind, so a change
// to the derivation, which would move every existing inbox, fails here.
func TestInboxDerivationVectors(t *testing.T) {
	key := testECDSAKey(t, 0x11)
	account := crypto.PubkeyToAddress(key.PublicKey)

	got, err := InboxKeyFromKey(testChain, key)
	if err != nil {
		t.Fatal(err)
	}
	if h := privHex(got); h != "149e20b14c1fe38fa777d2a8d0edcca6b555390e16aef15c8a5be4b79a4f563f" {
		t.Errorf("key: %s", h)
	}

	d := textDigest(HardwareDerivationText(testChain, account))
	sig, err := crypto.Sign(d[:], key) // RFC 6979: deterministic, as devices are
	if err != nil {
		t.Fatal(err)
	}
	got, err = InboxKeyFromHardware(testChain, account, sig)
	if err != nil {
		t.Fatal(err)
	}
	if h := privHex(got); h != "4c1a8238e903b25e41c081048a986bb6e9e2b6c2c1548c5a972b9aca0fbc2372" {
		t.Errorf("hw: %s", h)
	}
	// v written as 27/28 gives the same inbox as 0/1.
	sig27 := bytes.Clone(sig)
	sig27[64] += 27
	if again, err := InboxKeyFromHardware(testChain, account, sig27); err != nil || !again.Key.Equals(&got.Key) {
		t.Error("v = 27/28 gives another inbox")
	}

	seed := bytes.Repeat([]byte{0x22}, 64)
	got, err = InboxKeyFromSeed(testChain, account, seed)
	if err != nil {
		t.Fatal(err)
	}
	if h := privHex(got); h != "1781a39a920d7997e62f051929bb302398802e585113e13b5f86376684d2e41f" {
		t.Errorf("pq: %s", h)
	}
}

func TestInboxDerivationProperties(t *testing.T) {
	key := testECDSAKey(t, 0x11)
	account := crypto.PubkeyToAddress(key.PublicKey)
	other := util.HexToAddress("0x00000000000000000000000000000000000000aa")
	ikm := bytes.Repeat([]byte{0x22}, 64)

	a1, _ := deriveInbox(InboxKindPQ, ikm, testChain, account)
	a2, _ := deriveInbox(InboxKindPQ, ikm, testChain, account)
	if !a1.Key.Equals(&a2.Key) {
		t.Fatal("not deterministic")
	}
	for name, k := range map[string]func() (*btcec.PrivateKey, error){
		"chain":   func() (*btcec.PrivateKey, error) { return deriveInbox(InboxKindPQ, ikm, 2111, account) },
		"address": func() (*btcec.PrivateKey, error) { return deriveInbox(InboxKindPQ, ikm, testChain, other) },
		"kind":    func() (*btcec.PrivateKey, error) { return deriveInbox(InboxKindKey, ikm, testChain, account) },
	} {
		b, err := k()
		if err != nil {
			t.Fatal(err)
		}
		if b.Key.Equals(&a1.Key) {
			t.Errorf("same inbox for another %s", name)
		}
	}

	// The info is exactly §5.1's, lowercase address and counter byte.
	want, _ := hkdf.Key(sha256.New, ikm, []byte("parallax-payreq/v1"),
		"inbox/pq/2110/"+strings.ToLower(account.Hex())+"\x00", 32)
	if privHex(a1) != hex.EncodeToString(want) {
		t.Fatal("info doesn't follow §5.1")
	}

	if _, err := InboxKeyFromSeed(testChain, account, ikm[:63]); !errors.Is(err, ErrInboxIKM) {
		t.Fatalf("63-byte seed: %v", err)
	}
	if _, err := InboxKeyFromHardware(testChain, account, make([]byte, 64)); !errors.Is(err, ErrInboxIKM) {
		t.Fatalf("64-byte signature: %v", err)
	}
	// A signature by another account, or over other text, is refused.
	d := textDigest(HardwareDerivationText(testChain, account))
	sig, _ := crypto.Sign(d[:], testECDSAKey(t, 0x12))
	if _, err := InboxKeyFromHardware(testChain, account, sig); !errors.Is(err, ErrHardwareSig) {
		t.Fatalf("another account's signature: %v", err)
	}
	d = textDigest(HardwareDerivationText(2111, account))
	sig, _ = crypto.Sign(d[:], key)
	if _, err := InboxKeyFromHardware(testChain, account, sig); !errors.Is(err, ErrHardwareSig) {
		t.Fatalf("another chain's text: %v", err)
	}
}

// TestInboxDerivationRetry forces outputs of 0 and n to reach the
// counter's retry.
func TestInboxDerivationRetry(t *testing.T) {
	real := inboxHKDF
	t.Cleanup(func() { inboxHKDF = real })
	n := btcec.S256().N.FillBytes(make([]byte, 32))
	var infos []string
	inboxHKDF = func(ikm []byte, info string) ([]byte, error) {
		infos = append(infos, info)
		switch info[len(info)-1] {
		case 0:
			return make([]byte, 32), nil
		case 1:
			return bytes.Clone(n), nil
		}
		return real(ikm, info)
	}
	account := util.HexToAddress("0x00000000000000000000000000000000000000aa")
	ikm := bytes.Repeat([]byte{0x22}, 64)
	got, err := deriveInbox(InboxKindPQ, ikm, testChain, account)
	if err != nil {
		t.Fatal(err)
	}
	if len(infos) != 3 {
		t.Fatalf("%d tries", len(infos))
	}
	want, _ := real(ikm, infos[0][:len(infos[0])-1]+"\x02")
	if privHex(got) != hex.EncodeToString(want) {
		t.Fatal("retry didn't take counter 2")
	}

	inboxHKDF = func([]byte, string) ([]byte, error) { return make([]byte, 32), nil }
	if _, err := deriveInbox(InboxKindPQ, ikm, testChain, account); !errors.Is(err, ErrInboxDerive) {
		t.Fatalf("no valid output: %v", err)
	}
}

func TestHardwareDerivationText(t *testing.T) {
	a := util.HexToAddress("0x5aaeb6053f3e94c9b9a09f33669435e7ef1beaed")
	want := "Parallax payment inbox key\nChain: 2110\nAccount: 0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed\nSign this only in Parallax Wallet."
	if got := HardwareDerivationText(2110, a); got != want {
		t.Fatalf("%q", got)
	}
}

func testStatement(t *testing.T) *Statement {
	t.Helper()
	return &Statement{
		Chain:   testChain,
		Account: util.HexToAddress("0x5aaeb6053f3e94c9b9a09f33669435e7ef1beaed"),
		Inbox:   PublicKeyHex(testInbox(t, 0x33)),
		Open:    true,
		Issued:  1765800000,
	}
}

func TestStatementRoundTrip(t *testing.T) {
	s := testStatement(t)
	text := s.String()
	want := "Parallax payment inbox\nChain: 2110\nAccount: 0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed\nInbox: " +
		s.Inbox + "\nStatus: open\nIssued: 1765800000"
	if text != want {
		t.Fatalf("%q", text)
	}
	got, err := ParseStatement(text)
	if err != nil {
		t.Fatal(err)
	}
	if *got != *s {
		t.Fatalf("%+v", got)
	}
	s.Open = false
	if got, err := ParseStatement(s.String()); err != nil || got.Open || !strings.Contains(s.String(), "Status: closed") {
		t.Fatalf("closed: %v", err)
	}
	// D is EIP-191's personal_sign hash of the text.
	d := s.Digest()
	if !bytes.Equal(d[:], crypto.Keccak256([]byte("\x19Ethereum Signed Message:\n"+itoa(len(s.String()))+s.String()))) {
		t.Fatal("digest isn't EIP-191")
	}
}

func itoa(n int) string { return big.NewInt(int64(n)).String() }

func TestStatementStrictParse(t *testing.T) {
	good := testStatement(t).String()
	lower := strings.Replace(good, "0x5aAeb6053F3E94C9b9A09f33669435E7Ef1BeAed", "0x5aaeb6053f3e94c9b9a09f33669435e7ef1beaed", 1)
	inbox := PublicKeyHex(testInbox(t, 0x33))
	for name, text := range map[string]string{
		"trailing newline":   good + "\n",
		"CRLF":               strings.ReplaceAll(good, "\n", "\r\n"),
		"title":              strings.Replace(good, "Parallax payment inbox\n", "Parallax payment inbox key\n", 1),
		"lowercase address":  lower,
		"chain 0":            strings.Replace(good, "Chain: 2110", "Chain: 0", 1),
		"chain leading zero": strings.Replace(good, "Chain: 2110", "Chain: 02110", 1),
		"chain sign":         strings.Replace(good, "Chain: 2110", "Chain: +2110", 1),
		"uppercase inbox":    strings.Replace(good, inbox, strings.ToUpper(inbox), 1),
		"inbox off curve":    strings.Replace(good, inbox, strings.Repeat("f", 64), 1),
		"status":             strings.Replace(good, "Status: open", "Status: Open", 1),
		"issued zero pad":    strings.Replace(good, "Issued: 1765800000", "Issued: 01765800000", 1),
		"issued overflow":    strings.Replace(good, "Issued: 1765800000", "Issued: 18446744073709551616", 1),
		"issued space":       strings.Replace(good, "Issued: 1765800000", "Issued:  1765800000", 1),
		"missing line":       strings.Replace(good, "Status: open\n", "", 1),
		"extra line":         good + "\nMemo: hi",
		"line order":         strings.Replace(strings.Replace(good, "Status: open", "XX", 1), "Issued: 1765800000", "Status: open", 1),
	} {
		if _, err := ParseStatement(text); !errors.Is(err, ErrStatement) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestECDSAProof(t *testing.T) {
	key := testECDSAKey(t, 0x44)
	s := testStatement(t)
	s.Account = crypto.PubkeyToAddress(key.PublicKey)
	p, err := SignECDSAProof(s, key)
	if err != nil {
		t.Fatal(err)
	}
	if p.Sig[64] != 27 && p.Sig[64] != 28 {
		t.Fatalf("v = %d", p.Sig[64])
	}
	var c Checker
	ctx := context.Background()
	if err := c.VerifyProof(ctx, s, p); err != nil {
		t.Fatal(err)
	}
	// v as 0/1 is accepted too.
	raw := bytes.Clone(p.Sig)
	raw[64] -= 27
	if err := c.VerifyProof(ctx, s, &Proof{Type: ProofECDSA, Sig: raw}); err != nil {
		t.Fatalf("v 0/1: %v", err)
	}
	// JSON round trip.
	j, _ := json.Marshal(p)
	var back Proof
	if err := json.Unmarshal(j, &back); err != nil || !bytes.Equal(back.Sig, p.Sig) || back.Type != ProofECDSA {
		t.Fatalf("round trip %s: %v", j, err)
	}

	other := *s
	other.Issued++
	if err := c.VerifyProof(ctx, &other, p); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("other statement: %v", err)
	}
	other = *s
	other.Account = util.HexToAddress("0x00000000000000000000000000000000000000aa")
	if err := c.VerifyProof(ctx, &other, p); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("other account: %v", err)
	}
	bad := bytes.Clone(p.Sig)
	bad[64] = 29
	if err := c.VerifyProof(ctx, s, &Proof{Type: ProofECDSA, Sig: bad}); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("v = 29: %v", err)
	}
	for _, j := range []string{
		`{"type":"ecdsa","sig":"` + hex.EncodeToString(p.Sig) + `"}`,
		`{"type":"ecdsa","sig":"0x00"}`,
		`{"type":"ecdsa","sig":"` + hex0x(p.Sig) + `","extra":1}`,
		`{"type":"rsa","sig":"` + hex0x(p.Sig) + `"}`,
	} {
		if err := json.Unmarshal([]byte(j), &back); err == nil {
			t.Errorf("accepted %s", j)
		}
	}
}

// pqFixture is a quantum-safe account's keys on the dev chain's
// deployment; SLH-DSA keys come from fixed material, so signatures with a
// fixed randomizer are the same on every run.
type pqFixture struct {
	dep  pq.Deployment
	slh  *pq.SLHKey
	leg  *ecdsa.PrivateKey // nil: leg off
	keys pq.Signer
	addr util.Address
}

func newPQFixture(t *testing.T, material byte, leg *ecdsa.PrivateKey, gen int64) *pqFixture {
	t.Helper()
	l, err := pq.DevDeployments(testChain)
	if err != nil {
		t.Fatal(err)
	}
	slh, err := pq.NewSLHKey(bytes.Repeat([]byte{material}, 48))
	if err != nil {
		t.Fatal(err)
	}
	f := &pqFixture{dep: l.Entries[0], slh: slh, leg: leg}
	f.keys = pq.Signer{Verifier: f.dep.Verifier, PQKey: pq.AccountKey(slh.Public()), KeyGeneration: big.NewInt(gen)}
	if leg != nil {
		f.keys.ECDSASigner = crypto.PubkeyToAddress(leg.PublicKey)
	}
	if f.addr, err = f.dep.Predict(f.keys.PQKey, f.keys.ECDSASigner, f.keys.KeyGeneration); err != nil {
		t.Fatal(err)
	}
	return f
}

// sign makes the proof, with the proof's key fields set to proofKeys (the
// keys the address was predicted from, which may not be the signer's).
func (f *pqFixture) sign(t *testing.T, s *Statement, proofKeys *pq.Signer) *Proof {
	t.Helper()
	d := s.Digest()
	slhSig, err := f.slh.Sign(d, bytes.Repeat([]byte{7}, 16))
	if err != nil {
		t.Fatal(err)
	}
	var ecdsaSig []byte
	if f.leg != nil {
		if ecdsaSig, err = pq.SignECDSA(f.leg, d); err != nil {
			t.Fatal(err)
		}
	}
	p, err := NewPQProof(proofKeys, slhSig, ecdsaSig)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// fakeState is an account's chain state.
type fakeState struct {
	code    []byte
	signer  *pq.Signer
	err     error
	reads   int
	signers int
}

func (f *fakeState) Code(context.Context, util.Address) ([]byte, error) {
	f.reads++
	return f.code, f.err
}

func (f *fakeState) Signer(context.Context, util.Address) (*pq.Signer, error) {
	f.signers++
	return f.signer, f.err
}

// The PQ fixtures sign with SLH-DSA, which takes a while: each test's
// signatures are made once and shared.
var (
	pqOnce                sync.Once
	pqOff, pqOn, pqRotate *pqFixture
	pqOffStmt, pqOnStmt   *Statement
	pqOffProof, pqOnProof *Proof
	pqRotatedProof        *Proof
)

func pqFixtures(t *testing.T) {
	pqOnce.Do(func() {
		pqOff = newPQFixture(t, 0x55, nil, 0)
		pqOn = newPQFixture(t, 0x66, testECDSAKey(t, 0x77), 0)
		// The rotated account: pqOff's address, now holding pqRotate's keys.
		pqRotate = newPQFixture(t, 0x88, testECDSAKey(t, 0x99), 1)

		pqOffStmt = testStatement(t)
		pqOffStmt.Account = pqOff.addr
		pqOffProof = pqOff.sign(t, pqOffStmt, &pqOff.keys)

		pqOnStmt = testStatement(t)
		pqOnStmt.Account = pqOn.addr
		pqOnProof = pqOn.sign(t, pqOnStmt, &pqOn.keys)

		// After rotate() the account's new keys sign, but a proof still
		// names the keys the address came from.
		pqRotatedProof = pqRotate.sign(t, pqOffStmt, &pqOff.keys)
	})
	if pqOffProof == nil || pqOnProof == nil || pqRotatedProof == nil {
		t.Fatal("PQ fixtures failed")
	}
}

func TestPQProofNoCode(t *testing.T) {
	pqFixtures(t)
	ctx := context.Background()
	c := &Checker{State: &fakeState{}, Deployments: []pq.Deployment{pqOff.dep}}

	// Leg off: ecdsaSig null.
	if err := c.VerifyProof(ctx, pqOffStmt, pqOffProof); err != nil {
		t.Fatalf("leg off: %v", err)
	}
	j, _ := json.Marshal(pqOffProof)
	if !strings.Contains(string(j), `"ecdsaSig":null`) || !strings.Contains(string(j), `"keyGeneration":"0"`) {
		t.Fatalf("%.200s", j)
	}
	var back Proof
	if err := json.Unmarshal(j, &back); err != nil {
		t.Fatal(err)
	}
	if err := c.VerifyProof(ctx, pqOffStmt, &back); err != nil {
		t.Fatalf("after JSON: %v", err)
	}

	// Leg on: both signatures needed.
	if err := c.VerifyProof(ctx, pqOnStmt, pqOnProof); err != nil {
		t.Fatalf("leg on: %v", err)
	}
	noLeg := *pqOnProof
	noLeg.ECDSASig = nil
	if err := c.VerifyProof(ctx, pqOnStmt, &noLeg); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("leg on, no ECDSA signature: %v", err)
	}
	wrongLeg := *pqOnProof
	d := pqOnStmt.Digest()
	wrongLeg.ECDSASig, _ = pq.SignECDSA(testECDSAKey(t, 0x12), d)
	if err := c.VerifyProof(ctx, pqOnStmt, &wrongLeg); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("leg on, another key's ECDSA signature: %v", err)
	}

	// Keys that don't predict the account, a verifier with no deployment,
	// another chain's deployment, or another statement: all invalid.
	otherKeys := *pqOffProof
	otherKeys.KeyGeneration = big.NewInt(1)
	if err := c.VerifyProof(ctx, pqOffStmt, &otherKeys); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("keys not predicting the account: %v", err)
	}
	otherVerifier := *pqOffProof
	otherVerifier.Verifier = util.HexToAddress("0x00000000000000000000000000000000000000aa")
	if err := c.VerifyProof(ctx, pqOffStmt, &otherVerifier); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("unknown verifier: %v", err)
	}
	dep := pqOff.dep
	dep.ChainID = 2111
	if err := (&Checker{State: &fakeState{}, Deployments: []pq.Deployment{dep}}).VerifyProof(ctx, pqOffStmt, pqOffProof); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("another chain's deployment: %v", err)
	}
	later := *pqOffStmt
	later.Issued++
	if err := c.VerifyProof(ctx, &later, pqOffProof); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("another statement: %v", err)
	}

	if err := (&Checker{}).VerifyProof(ctx, pqOffStmt, pqOffProof); !errors.Is(err, ErrNoChainState) {
		t.Fatalf("no state: %v", err)
	}
	boom := errors.New("node down")
	if err := (&Checker{State: &fakeState{err: boom}}).VerifyProof(ctx, pqOffStmt, pqOffProof); !errors.Is(err, boom) {
		t.Fatalf("node error: %v", err)
	}
}

// TestPQProofRotated: once the account has code, signer()'s keys are the
// ones checked and the proof's key fields are ignored.
func TestPQProofRotated(t *testing.T) {
	pqFixtures(t)
	ctx := context.Background()
	st := &fakeState{code: []byte{0x60}, signer: &pqRotate.keys}
	c := &Checker{State: st, Deployments: []pq.Deployment{pqOff.dep}}

	if err := c.VerifyProof(ctx, pqOffStmt, pqRotatedProof); err != nil {
		t.Fatalf("rotated account: %v", err)
	}
	// The original keys no longer speak for it, even though the proof's
	// fields still predict the address.
	if err := c.VerifyProof(ctx, pqOffStmt, pqOffProof); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("pre-rotation keys: %v", err)
	}
	// With no code, the rotated signature doesn't match the predicted keys.
	c.State = &fakeState{}
	if err := c.VerifyProof(ctx, pqOffStmt, pqRotatedProof); !errors.Is(err, ErrProofInvalid) {
		t.Fatalf("rotated signature, no code: %v", err)
	}
}

func announce(t *testing.T, inbox *btcec.PrivateKey, key *ecdsa.PrivateKey, issued uint64, open bool, createdAt int64) Event {
	t.Helper()
	s := &Statement{
		Chain: testChain, Account: crypto.PubkeyToAddress(key.PublicKey),
		Inbox: PublicKeyHex(inbox), Open: open, Issued: issued,
	}
	p, err := SignECDSAProof(s, key)
	if err != nil {
		t.Fatal(err)
	}
	e, err := NewAnnouncement(inbox, s, p, 20, createdAt)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestAnnouncementEvent(t *testing.T) {
	key := testECDSAKey(t, 0x44)
	inbox := testInbox(t, 0x33)
	e := announce(t, inbox, key, 100, true, 1000)
	account := crypto.PubkeyToAddress(key.PublicKey)

	if e.Kind != KindAnnouncement || e.PubKey != PublicKeyHex(inbox) || e.CreatedAt != 1000 {
		t.Fatalf("%+v", e)
	}
	if len(e.Tags) != 1 || e.Tags[0][0] != "d" || e.Tags[0][1] != "2110:"+strings.ToLower(account.Hex()) {
		t.Fatalf("tags %v", e.Tags)
	}
	var content map[string]json.RawMessage
	if err := json.Unmarshal([]byte(e.Content), &content); err != nil {
		t.Fatal(err)
	}
	if string(content["v"]) != "1" || string(content["pow"]) != "20" || len(content) != 4 {
		t.Fatalf("content %s", e.Content)
	}
	a, err := ParseAnnouncement(&e)
	if err != nil {
		t.Fatal(err)
	}
	if a.PoW != 20 || !a.Statement.Open || a.Statement.Account != account || a.Proof.Type != ProofECDSA {
		t.Fatalf("%+v", a)
	}

	// The statement's inbox must sign the event.
	s := a.Statement
	if _, err := NewAnnouncement(testInbox(t, 0x34), &s, &a.Proof, 20, 1000); !errors.Is(err, ErrAnnounceSigner) {
		t.Fatalf("built with another key: %v", err)
	}
	forged := e
	forged.Sign(testInbox(t, 0x34))
	if _, err := ParseAnnouncement(&forged); !errors.Is(err, ErrAnnounceSigner) {
		t.Fatalf("signed by another key: %v", err)
	}
	tampered := e
	tampered.CreatedAt++
	if _, err := ParseAnnouncement(&tampered); err == nil {
		t.Fatal("tampered event accepted")
	}
	wrongTag := e
	wrongTag.Tags = [][]string{{"d", "2111:" + strings.ToLower(account.Hex())}}
	wrongTag.Sign(inbox)
	if _, err := ParseAnnouncement(&wrongTag); !errors.Is(err, ErrAnnounceTarget) {
		t.Fatalf("wrong d tag: %v", err)
	}
	for name, content := range map[string]string{
		"version":   strings.Replace(e.Content, `"v":1`, `"v":2`, 1),
		"pow":       strings.Replace(e.Content, `"pow":20`, `"pow":257`, 1),
		"extra":     strings.Replace(e.Content, `"pow":20`, `"pow":20,"x":1`, 1),
		"statement": strings.Replace(e.Content, `Status: open`, `Status: maybe`, 1),
	} {
		bad := e
		bad.Content = content
		bad.Sign(inbox)
		if _, err := ParseAnnouncement(&bad); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestLookup(t *testing.T) {
	ctx := context.Background()
	key := testECDSAKey(t, 0x44)
	account := crypto.PubkeyToAddress(key.PublicKey)
	in1, in2 := testInbox(t, 0x33), testInbox(t, 0x34)
	var c Checker

	// Newest Issued wins, whatever created_at says, and replacing the
	// inbox key is allowed.
	old := announce(t, in1, key, 100, true, 5000)
	newer := announce(t, in2, key, 200, true, 1000)
	a, err := c.Lookup(ctx, testChain, account, []Event{old, newer})
	if err != nil || a == nil || a.Statement.Inbox != PublicKeyHex(in2) {
		t.Fatalf("newest: %+v, %v", a, err)
	}

	// An older open replayed after a later closed stays closed.
	closed := announce(t, in2, key, 300, false, 2000)
	replay := old
	if a, err := c.Lookup(ctx, testChain, account, []Event{closed, replay, newer}); err != nil || a != nil {
		t.Fatalf("replay after close: %+v, %v", a, err)
	}
	if a, err := c.Latest(ctx, testChain, account, []Event{replay, closed}); err != nil || a == nil || a.Statement.Open {
		t.Fatalf("latest closed: %+v, %v", a, err)
	}
	// Reopening takes a later statement still.
	reopened := announce(t, in1, key, 400, true, 3000)
	if a, _ := c.Lookup(ctx, testChain, account, []Event{closed, reopened}); a == nil || a.Statement.Inbox != PublicKeyHex(in1) {
		t.Fatal("reopen")
	}

	// Invalid events are discarded: another account's proof with a later
	// Issued, a forged event signature, another chain, another account.
	other := testECDSAKey(t, 0x45)
	forgedProof := func() Event {
		s := &Statement{Chain: testChain, Account: account, Inbox: PublicKeyHex(in1), Open: false, Issued: 900}
		p, _ := SignECDSAProof(s, other)
		e, _ := NewAnnouncement(in1, s, p, 20, 1)
		return e
	}()
	badSig := announce(t, in1, key, 901, false, 1)
	badSig.Sig = strings.Repeat("0", 128)
	otherAccount := announce(t, in1, other, 902, true, 1)
	a, err = c.Lookup(ctx, testChain, account, []Event{forgedProof, badSig, otherAccount, newer})
	if err != nil || a == nil || a.Statement.Issued != 200 {
		t.Fatalf("invalid not discarded: %+v, %v", a, err)
	}
	if a, err := c.Lookup(ctx, 2111, account, []Event{newer}); err != nil || a != nil {
		t.Fatalf("another chain: %+v, %v", a, err)
	}
	if a, err := c.Lookup(ctx, testChain, account, nil); err != nil || a != nil {
		t.Fatalf("none: %+v, %v", a, err)
	}

	// A tie on Issued goes to closed.
	tieOpen := announce(t, in1, key, 500, true, 9000)
	tieClosed := announce(t, in2, key, 500, false, 1)
	if a, _ := c.Lookup(ctx, testChain, account, []Event{tieOpen, tieClosed}); a != nil {
		t.Fatal("tie went to open")
	}
}

// TestLookupPQ: the account's chain state is read once per lookup, and a
// node error is an error, not "no inbox".
func TestLookupPQ(t *testing.T) {
	pqFixtures(t)
	ctx := context.Background()
	inbox := testInbox(t, 0x33)
	e, err := NewAnnouncement(inbox, pqOffStmt, pqOffProof, 16, 1)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := NewAnnouncement(inbox, pqOffStmt, pqRotatedProof, 16, 2)
	if err != nil {
		t.Fatal(err)
	}
	st := &fakeState{}
	c := &Checker{State: st, Deployments: []pq.Deployment{pqOff.dep}}
	a, err := c.Lookup(ctx, testChain, pqOff.addr, []Event{rotated, e})
	if err != nil || a == nil || a.Event.ID != e.ID || a.PoW != 16 {
		t.Fatalf("%+v, %v", a, err)
	}
	if st.reads != 1 {
		t.Fatalf("code read %d times", st.reads)
	}

	st = &fakeState{code: []byte{0x60}, signer: &pqRotate.keys}
	c.State = st
	if a, err := c.Lookup(ctx, testChain, pqOff.addr, []Event{e, rotated}); err != nil || a == nil || a.Event.ID != rotated.ID {
		t.Fatalf("rotated: %+v, %v", a, err)
	}
	if st.reads != 1 || st.signers != 1 {
		t.Fatalf("state read %d/%d times", st.reads, st.signers)
	}

	boom := errors.New("node down")
	c.State = &fakeState{err: boom}
	if _, err := c.Lookup(ctx, testChain, pqOff.addr, []Event{e}); !errors.Is(err, boom) {
		t.Fatalf("node error: %v", err)
	}
	if _, err := (&Checker{}).Lookup(ctx, testChain, pqOff.addr, []Event{e}); !errors.Is(err, ErrNoChainState) {
		t.Fatalf("no state: %v", err)
	}
}
