// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package pq

import (
	"embed"
	"encoding/json"
	"fmt"

	"github.com/ParallaxProtocol/parallax/v2/crypto"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/util/hexutil"
)

// The contracts, pinned from the contracts repository, for chains the
// wallet makes itself: the development chain places them in its genesis
// and lists them, so quantum-safe accounts can be tried end to end. A
// real network's deployment list ships in deployments.json.

//go:embed artifacts/*.json
var artifacts embed.FS

// Artifact is a pinned contract's code.
type Artifact struct {
	Contract string        `json:"contract"`
	Commit   string        `json:"commit"`
	Creation hexutil.Bytes `json:"creation"`
	Runtime  hexutil.Bytes `json:"runtime"`
}

// LoadArtifact reads a pinned contract: PQAccount, PQAccountFactory,
// SlhDsaSha2_128sVerifier or DryRunHarness.
func LoadArtifact(name string) (Artifact, error) {
	b, err := artifacts.ReadFile("artifacts/" + name + ".json")
	if err != nil {
		return Artifact{}, err
	}
	var a Artifact
	if err := json.Unmarshal(b, &a); err != nil {
		return Artifact{}, err
	}
	if len(a.Runtime) == 0 {
		return Artifact{}, fmt.Errorf("pq: artifact %s has no code", name)
	}
	return a, nil
}

// Where a development genesis places the contracts.
var (
	DevFactory  = util.HexToAddress("0x00000000000000000000000000000000000Fac70")
	DevVerifier = util.HexToAddress("0x000000000000000000000000000000000005e1f0")
)

// DevGenesis is the code to place at DevFactory and DevVerifier.
func DevGenesis() (map[util.Address][]byte, error) {
	fac, err := LoadArtifact("PQAccountFactory")
	if err != nil {
		return nil, err
	}
	ver, err := LoadArtifact("SlhDsaSha2_128sVerifier")
	if err != nil {
		return nil, err
	}
	return map[util.Address][]byte{DevFactory: fac.Runtime, DevVerifier: ver.Runtime}, nil
}

// DevDeployments is the deployment list of a chain DevGenesis set up.
func DevDeployments(chainID uint64) (*DeploymentList, error) {
	acct, err := LoadArtifact("PQAccount")
	if err != nil {
		return nil, err
	}
	code, err := DevGenesis()
	if err != nil {
		return nil, err
	}
	return &DeploymentList{Version: 1, Entries: []Deployment{{
		ChainID: chainID, Factory: DevFactory, FactoryCodeHash: crypto.Keccak256Hash(code[DevFactory]),
		Verifier: DevVerifier, VerifierCodeHash: crypto.Keccak256Hash(code[DevVerifier]), Helpers: []Helper{},
		AccountCodeHash: crypto.Keccak256Hash(acct.Runtime), AccountCreationCode: acct.Creation,
		KeyType: KeyTypeSLHDSA128s, VerifyGasBound: 1_570_000,
	}}}, nil
}
