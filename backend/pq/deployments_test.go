// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"strings"
	"testing"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

type artifact struct {
	Contract string        `json:"contract"`
	Commit   string        `json:"commit"`
	Dirty    bool          `json:"dirty"`
	Creation hexutil.Bytes `json:"creation"`
	Runtime  hexutil.Bytes `json:"runtime"`
}

// loadArtifact reads a contract pinned from contracts/
// (contracts/script/export-artifacts.sh, held to the build by
// check-artifacts.sh).
func loadArtifact(t *testing.T, name string) artifact {
	t.Helper()
	b, err := os.ReadFile("testdata/contracts/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	var a artifact
	if err := json.Unmarshal(b, &a); err != nil {
		t.Fatal(err)
	}
	if a.Dirty {
		t.Fatalf("%s was exported from uncommitted sources", name)
	}
	return a
}

func testEntry(t *testing.T) Deployment {
	acct := loadArtifact(t, "PQAccount")
	fac := loadArtifact(t, "PQAccountFactory")
	ver := loadArtifact(t, "SlhDsaSha2_128sVerifier")
	return Deployment{
		ChainID: 2110, Factory: util.Address{0xfa}, FactoryCodeHash: crypto.Keccak256Hash(fac.Runtime),
		Verifier: util.Address{0x5e}, VerifierCodeHash: crypto.Keccak256Hash(ver.Runtime), Helpers: []Helper{},
		AccountCodeHash: crypto.Keccak256Hash(acct.Runtime), AccountCreationCode: acct.Creation,
		KeyType: KeyTypeSLHDSA128s, VerifyGasBound: 950_000,
	}
}

func TestEmbeddedDeploymentsParse(t *testing.T) {
	l, err := Deployments()
	if err != nil {
		t.Fatal(err)
	}
	// Every shipped entry is the pinned build: its account creation code
	// and code hash are the pinned PQAccount's, and its factory's code
	// carries that creation code (an entry of another build ships with
	// that build's artifacts pinned beside these)
	acct := loadArtifact(t, "PQAccount")
	fac := loadArtifact(t, "PQAccountFactory")
	ver := loadArtifact(t, "SlhDsaSha2_128sVerifier")
	for i, e := range l.Entries {
		switch {
		case !bytes.Equal(e.AccountCreationCode, acct.Creation) || e.AccountCodeHash != crypto.Keccak256Hash(acct.Runtime):
			t.Errorf("entry %d: the account isn't the pinned build", i)
		case e.FactoryCodeHash != crypto.Keccak256Hash(fac.Runtime) || !bytes.Contains(fac.Runtime, e.AccountCreationCode):
			t.Errorf("entry %d: the factory isn't the pinned build", i)
		case e.VerifierCodeHash != crypto.Keccak256Hash(ver.Runtime):
			t.Errorf("entry %d: the verifier isn't the pinned build", i)
		}
	}
	// Mainnet's one entry is the contracts deployed there
	// (contracts/deployments/2110.json); testnet has none
	main, err := l.Newest(MainnetChainID)
	if err != nil {
		t.Fatalf("no mainnet entry: %v", err)
	}
	if len(l.ForChain(MainnetChainID)) != 1 ||
		main.Verifier != util.HexToAddress("0x6061c1E1ed0a1e5D6385a93059E8900EC46B7c82") ||
		main.Factory != util.HexToAddress("0x36Ef0b5AE6fe9BaaeEab41f95b5028119991dfc4") ||
		main.VerifyGasBound != 950_000 || main.Deprecated != DeprecatedNone {
		t.Fatalf("the mainnet entry isn't the deployment: %+v", main)
	}
	if _, err := l.Newest(TestnetChainID); !errors.Is(err, ErrNoDeployment) {
		t.Fatalf("testnet entry: %v", err)
	}
}

func TestParseDeployments(t *testing.T) {
	e := testEntry(t)
	good := func() DeploymentList { return DeploymentList{Version: 1, Entries: []Deployment{e}} }
	enc := func(l any) []byte { b, _ := json.Marshal(l); return b }
	if _, err := ParseDeployments(enc(good())); err != nil {
		t.Fatal(err)
	}
	for name, mut := range map[string]func(*DeploymentList){
		"version 2":        func(l *DeploymentList) { l.Version = 2 },
		"no chain":         func(l *DeploymentList) { l.Entries[0].ChainID = 0 },
		"zero factory":     func(l *DeploymentList) { l.Entries[0].Factory = util.Address{} },
		"no code hash":     func(l *DeploymentList) { l.Entries[0].VerifierCodeHash = util.Hash{} },
		"no creation code": func(l *DeploymentList) { l.Entries[0].AccountCreationCode = nil },
		// The creation code and the account code hash of two builds
		"other build's account hash": func(l *DeploymentList) { l.Entries[0].AccountCodeHash = crypto.Keccak256Hash([]byte{0x60}) },
		"other build's creation code": func(l *DeploymentList) {
			l.Entries[0].AccountCreationCode = append(bytes.Clone(l.Entries[0].AccountCreationCode), 0)
		},
		"other key type":  func(l *DeploymentList) { l.Entries[0].KeyType = "ML-DSA-44" },
		"zero gas bound":  func(l *DeploymentList) { l.Entries[0].VerifyGasBound = 0 },
		"huge gas bound":  func(l *DeploymentList) { l.Entries[0].VerifyGasBound = 31_000_000 },
		"bad deprecation": func(l *DeploymentList) { l.Entries[0].Deprecated = "maybe" },
		"bad helper":      func(l *DeploymentList) { l.Entries[0].Helpers = []Helper{{}} },
		"duplicate":       func(l *DeploymentList) { l.Entries = append(l.Entries, l.Entries[0]) },
	} {
		l := good()
		l.Entries = append([]Deployment(nil), l.Entries...)
		mut(&l)
		if _, err := ParseDeployments(enc(l)); !errors.Is(err, ErrDeploymentList) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := ParseDeployments([]byte(strings.Replace(string(enc(good())), `"version":1`, `"version":1,"extra":1`, 1))); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestNewestAndForChain(t *testing.T) {
	a, b, c := testEntry(t), testEntry(t), testEntry(t)
	b.Factory, c.Factory = util.Address{0xfb}, util.Address{0xfc}
	c.Deprecated = DeprecatedMoveFunds
	other := testEntry(t)
	other.ChainID = 2111
	l := &DeploymentList{Version: 1, Entries: []Deployment{a, other, b, c}}
	if got := l.ForChain(2110); len(got) != 3 || got[0].Factory != a.Factory {
		t.Fatalf("ForChain = %d entries", len(got))
	}
	n, err := l.Newest(2110)
	if err != nil || n.Factory != b.Factory {
		t.Fatalf("Newest skipped the deprecated entry wrongly: %v %v", n.Factory, err)
	}
	if _, err := l.Newest(9); !errors.Is(err, ErrNoDeployment) {
		t.Fatal("entry for an unlisted chain")
	}
}

// TestPredict: the local CREATE2 prediction from the pinned creation code
// (the contracts' own tests check it equals deploy()).
func TestPredict(t *testing.T) {
	e := testEntry(t)
	pk := crypto.Keccak256([]byte("k"))
	signer := util.Address{0x51}
	got, err := e.Predict(pk, signer, big.NewInt(0))
	if err != nil {
		t.Fatal(err)
	}
	init, _ := e.InitCode(pk, signer, big.NewInt(0))
	want := crypto.CreateAddress2(e.Factory, [32]byte{}, crypto.Keccak256(init))
	if got != want {
		t.Fatalf("predict %s, want %s", got.Hex(), want.Hex())
	}
	// The init code is the creation code followed by the ABI-encoded
	// constructor arguments: 4 head words, then the key's length and data.
	if len(init) != len(e.AccountCreationCode)+6*32 {
		t.Fatalf("init code %d bytes", len(init))
	}
	for name, other := range map[string]func() (util.Address, error){
		"key":        func() (util.Address, error) { return e.Predict(crypto.Keccak256([]byte("k2")), signer, big.NewInt(0)) },
		"signer":     func() (util.Address, error) { return e.Predict(pk, util.Address{0x52}, big.NewInt(0)) },
		"generation": func() (util.Address, error) { return e.Predict(pk, signer, big.NewInt(1)) },
		"factory": func() (util.Address, error) {
			f := e
			f.Factory = util.Address{0xfd}
			return f.Predict(pk, signer, big.NewInt(0))
		},
		"verifier": func() (util.Address, error) {
			f := e
			f.Verifier = util.Address{0x5f}
			return f.Predict(pk, signer, big.NewInt(0))
		},
	} {
		if a, _ := other(); a == got {
			t.Errorf("changing the %s didn't change the address", name)
		}
	}
	if a, _ := e.Predict(pk, signer, nil); a != got {
		t.Fatal("nil generation isn't generation 0")
	}
}

func TestCheckCode(t *testing.T) {
	e := testEntry(t)
	e.Helpers = []Helper{{Address: util.Address{0x77}, CodeHash: crypto.Keccak256Hash([]byte{0x60})}}
	chain := map[util.Address][]byte{
		e.Factory:            loadArtifact(t, "PQAccountFactory").Runtime,
		e.Verifier:           loadArtifact(t, "SlhDsaSha2_128sVerifier").Runtime,
		e.Helpers[0].Address: {0x60},
	}
	get := func(a util.Address) ([]byte, error) { return chain[a], nil }
	if err := e.CheckCode(get); err != nil {
		t.Fatal(err)
	}
	for _, a := range []util.Address{e.Factory, e.Verifier, e.Helpers[0].Address} {
		saved := chain[a]
		chain[a] = append([]byte{0}, saved...)
		if err := e.CheckCode(get); !errors.Is(err, ErrCodeMismatch) {
			t.Errorf("changed code at %s accepted", a.Hex())
		}
		chain[a] = nil
		if err := e.CheckCode(get); !errors.Is(err, ErrCodeMismatch) {
			t.Errorf("no code at %s accepted", a.Hex())
		}
		chain[a] = saved
	}
	// Creation code that still deploys the account but isn't what the
	// factory deploys: the predicted addresses wouldn't be the factory's
	other := e
	other.AccountCreationCode = append([]byte{0x5b}, e.AccountCreationCode...)
	if err := other.validate(); err != nil {
		t.Fatalf("bad setup: %v", err)
	}
	if err := other.CheckCode(get); !errors.Is(err, ErrCodeMismatch) {
		t.Errorf("a factory that doesn't deploy the listed creation code accepted: %v", err)
	}
	if !e.IsAccountCode(loadArtifact(t, "PQAccount").Runtime) || e.IsAccountCode(nil) || e.IsAccountCode([]byte{1}) {
		t.Fatal("IsAccountCode")
	}
}

// TestABIMatchesArtifacts: every function in the wallet's hand-written ABI
// has a dispatcher entry (PUSH4 selector) in the compiled contract, so the
// ABI can't name a function the contracts don't have.
func TestABIMatchesArtifacts(t *testing.T) {
	for _, c := range []struct {
		name string
		abi  abi.ABI
	}{{"PQAccount", AccountABI}, {"PQAccountFactory", FactoryABI}, {"SlhDsaSha2_128sVerifier", VerifierABI}} {
		code := string(loadArtifact(t, c.name).Runtime)
		for m, method := range c.abi.Methods {
			if !strings.Contains(code, string(append([]byte{0x63}, method.ID...))) {
				t.Errorf("%s: no dispatch for %s", c.name, m)
			}
		}
	}
}
