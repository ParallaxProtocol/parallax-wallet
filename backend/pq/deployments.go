// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"sync"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/script/abi"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

// The deployment list (spec §17): every (factory, verifier, scheme) the
// wallet supports, shipped with the wallet and never taken from the
// network. New accounts use a chain's newest usable entry; restore and
// contact checks go through every entry. An entry is never removed, only
// deprecated. Each entry's code hashes are checked against the chain
// before use (CheckCode).

//go:embed deployments.json
var embeddedDeployments []byte

// Deprecation actions an entry can carry (spec §17.1, §20).
const (
	DeprecatedNone      = ""
	DeprecatedRotate    = "rotate-away"      // a verifier problem: rotate to another entry's verifier
	DeprecatedMoveFunds = "move-new-version" // an account-code problem: move to a new account
)

// Helper is a verifier helper contract (spec §8).
type Helper struct {
	Address  util.Address `json:"address"`
	CodeHash util.Hash    `json:"codeHash"`
}

// Deployment is one deployment-list entry.
type Deployment struct {
	ChainID             uint64        `json:"chainId"`
	Factory             util.Address  `json:"factory"`
	FactoryCodeHash     util.Hash     `json:"factoryCodeHash"`
	Verifier            util.Address  `json:"verifier"`
	VerifierCodeHash    util.Hash     `json:"verifierCodeHash"`
	Helpers             []Helper      `json:"helpers"`
	AccountCodeHash     util.Hash     `json:"accountCodeHash"`
	AccountCreationCode hexutil.Bytes `json:"accountCreationCode"`
	KeyType             string        `json:"keyType"`
	VerifyGasBound      uint64        `json:"verifyGasBound"`
	Deprecated          string        `json:"deprecated"`
}

// DeploymentList is the list as shipped.
type DeploymentList struct {
	Version int          `json:"version"`
	Entries []Deployment `json:"entries"`
}

var (
	ErrDeploymentList = errors.New("pq: invalid deployment list")
	ErrNoDeployment   = errors.New("pq: no quantum-safe account deployment on this chain")
	ErrCodeMismatch   = errors.New("pq: deployed code doesn't match the deployment list")
)

// maxVerifyGasBound keeps a bad entry from making G absurd: nothing can be
// submitted above the node's fee cap anyway.
const maxVerifyGasBound = 30_000_000

// constructorArgs is the account constructor's ABI, for predict.
var constructorArgs = abi.Arguments{
	{Type: mustType("address")}, {Type: mustType("bytes")}, {Type: mustType("address")}, {Type: mustType("uint256")},
}

func mustType(t string) abi.Type {
	ty, err := abi.NewType(t, "", nil)
	if err != nil {
		panic(err)
	}
	return ty
}

// ParseDeployments parses and validates a deployment list.
func ParseDeployments(data []byte) (*DeploymentList, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var l DeploymentList
	if err := dec.Decode(&l); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrDeploymentList, err)
	}
	if l.Version != 1 {
		return nil, fmt.Errorf("%w: version %d", ErrDeploymentList, l.Version)
	}
	seen := map[[2]util.Address]bool{}
	for i := range l.Entries {
		e := &l.Entries[i]
		if err := e.validate(); err != nil {
			return nil, fmt.Errorf("%w: entry %d: %v", ErrDeploymentList, i, err)
		}
		k := [2]util.Address{e.Factory, e.Verifier}
		if seen[k] {
			return nil, fmt.Errorf("%w: entry %d repeats a factory and verifier", ErrDeploymentList, i)
		}
		seen[k] = true
	}
	return &l, nil
}

// Deployments is the list the wallet ships.
func Deployments() (*DeploymentList, error) {
	return ParseDeployments(embeddedDeployments)
}

func (e *Deployment) validate() error {
	zero := util.Address{}
	switch {
	case e.ChainID == 0:
		return errors.New("no chain ID")
	case e.Factory == zero || e.Verifier == zero:
		return errors.New("zero factory or verifier")
	case e.FactoryCodeHash == (util.Hash{}) || e.VerifierCodeHash == (util.Hash{}) || e.AccountCodeHash == (util.Hash{}):
		return errors.New("missing code hash")
	case len(e.AccountCreationCode) == 0:
		return errors.New("missing account creation code")
	case !creationDeploys(e.AccountCreationCode, e.AccountCodeHash):
		return errors.New("the account creation code doesn't deploy the listed account code")
	case e.KeyType != KeyTypeSLHDSA128s:
		return fmt.Errorf("unsupported key type %q", e.KeyType)
	case e.VerifyGasBound == 0 || e.VerifyGasBound > maxVerifyGasBound:
		return fmt.Errorf("verify gas bound %d out of range", e.VerifyGasBound)
	}
	switch e.Deprecated {
	case DeprecatedNone, DeprecatedRotate, DeprecatedMoveFunds:
	default:
		return fmt.Errorf("unknown deprecation %q", e.Deprecated)
	}
	for _, h := range e.Helpers {
		if h.Address == zero || h.CodeHash == (util.Hash{}) {
			return errors.New("incomplete helper")
		}
	}
	return nil
}

// verifiedCreation remembers creation code and account code hash pairs
// creationDeploys has checked, so a list parsed again costs one hash.
var verifiedCreation sync.Map // [2]util.Hash → struct{}

// creationDeploys reports whether some suffix of creation code hashes to
// want. Solidity's creation code ends with the runtime code it returns,
// and the account has no immutables to patch into it (every account's code
// is the same), so the runtime of the same build is one of its suffixes.
// It catches an entry whose creation code (what restore and predict use
// for addresses) and account code hash (what genuineness is judged by)
// come from different builds, where restore would find nothing. It doesn't
// prove that running the creation code returns that suffix: genuineness is
// still the listed hash of the code at an account's address on chain, and
// the shipped entries are pinned to the contracts' build by a test.
func creationDeploys(creation []byte, want util.Hash) bool {
	key := [2]util.Hash{crypto.Keccak256Hash(creation), want}
	if _, ok := verifiedCreation.Load(key); ok {
		return true
	}
	for i := range creation {
		if crypto.Keccak256Hash(creation[i:]) == want {
			verifiedCreation.Store(key, struct{}{})
			return true
		}
	}
	return false
}

// ForChain is every entry for a chain, oldest first: what restore and
// contact checks go through.
func (l *DeploymentList) ForChain(chainID uint64) []Deployment {
	var out []Deployment
	for _, e := range l.Entries {
		if e.ChainID == chainID {
			out = append(out, e)
		}
	}
	return out
}

// Newest is the entry new accounts on a chain are created with: the last
// one listed that isn't deprecated.
func (l *DeploymentList) Newest(chainID uint64) (Deployment, error) {
	es := l.ForChain(chainID)
	for i := len(es) - 1; i >= 0; i-- {
		if es[i].Deprecated == DeprecatedNone {
			return es[i], nil
		}
	}
	return Deployment{}, ErrNoDeployment
}

// InitCode is the account's CREATE2 init code for these keys.
func (e *Deployment) InitCode(pqKey []byte, ecdsaSigner util.Address, keyGeneration *big.Int) ([]byte, error) {
	if keyGeneration == nil {
		keyGeneration = new(big.Int)
	}
	args, err := constructorArgs.Pack(e.Verifier, pqKey, ecdsaSigner, keyGeneration)
	if err != nil {
		return nil, err
	}
	return append(bytes.Clone(e.AccountCreationCode), args...), nil
}

// Predict is the factory's predict(), computed locally (spec §17.1): the
// CREATE2 address, salt 0, of the account with these keys.
func (e *Deployment) Predict(pqKey []byte, ecdsaSigner util.Address, keyGeneration *big.Int) (util.Address, error) {
	init, err := e.InitCode(pqKey, ecdsaSigner, keyGeneration)
	if err != nil {
		return util.Address{}, err
	}
	return crypto.CreateAddress2(e.Factory, [32]byte{}, crypto.Keccak256(init)), nil
}

// CheckCode checks the entry's contracts on chain: the factory, verifier
// and every helper must have exactly the listed code, and the factory's
// code must carry the entry's account creation code, which is what it
// deploys, so the addresses predicted from that code are the factory's.
// An entry that fails isn't used (spec §17); code is what eth_getCode
// returns.
func (e *Deployment) CheckCode(code func(util.Address) ([]byte, error)) error {
	check := func(name string, a util.Address, want util.Hash) ([]byte, error) {
		c, err := code(a)
		if err != nil {
			return nil, err
		}
		if len(c) == 0 || crypto.Keccak256Hash(c) != want {
			return nil, fmt.Errorf("%w: %s %s", ErrCodeMismatch, name, a.Hex())
		}
		return c, nil
	}
	fc, err := check("factory", e.Factory, e.FactoryCodeHash)
	if err != nil {
		return err
	}
	if !bytes.Contains(fc, e.AccountCreationCode) {
		return fmt.Errorf("%w: factory %s doesn't deploy the listed account code", ErrCodeMismatch, e.Factory.Hex())
	}
	if _, err := check("verifier", e.Verifier, e.VerifierCodeHash); err != nil {
		return err
	}
	for _, h := range e.Helpers {
		if _, err := check("verifier helper", h.Address, h.CodeHash); err != nil {
			return err
		}
	}
	return nil
}

// IsAccountCode reports whether code is a genuine PQAccount's runtime
// code under this entry. Genuine code alone doesn't make an account
// someone's: that takes the factory's AccountDeployed event (spec §19.1).
func (e *Deployment) IsAccountCode(code []byte) bool {
	return len(code) > 0 && crypto.Keccak256Hash(code) == e.AccountCodeHash
}
