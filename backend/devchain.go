// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"fmt"
	"github.com/ParallaxProtocol/parallax-wallet/backend/pq"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/ParallaxProtocol/parallax/v2/kernel/chainparams"
	"github.com/ParallaxProtocol/parallax/v2/node"
	"github.com/ParallaxProtocol/parallax/v2/node/fullnode/downloader"
	"github.com/ParallaxProtocol/parallax/v2/node/nodeconfig"
	"github.com/ParallaxProtocol/parallax/v2/util"
	"github.com/ParallaxProtocol/parallax/v2/validation"
	"github.com/ParallaxProtocol/parallax/v2/validation/rawdb"
	"github.com/ParallaxProtocol/parallax/v2/wallet/keystore"
)

// The development chain: in development builds (make dev) the embedded node
// can run the equivalent of `parallaxd --dev` instead of joining mainnet. A
// private clique chain sealed by a signer key of its own, a block every
// devPeriod seconds whether or not anything was sent, no peers, and a
// genesis that funds an address of the developer's choosing so the wallet
// has something to send.

// devNetworkID is the network ID `parallaxd --dev` uses; the chain ID comes
// from its genesis (chainparams.AllCliqueProtocolChanges).
const devNetworkID = 1337

// devGasLimit is --dev.gaslimit's default.
const devGasLimit = 11_500_000

// devPeriodDefault is the development chain's block time in seconds, as
// --dev.period sets it: often enough not to wait long for a confirmation,
// seldom enough to see a sent transaction pending before it's sealed.
const devPeriodDefault = 5

// devPeriod is the development chain's block time in seconds:
// PARALLAX_DEV_PERIOD when set, else devPeriodDefault. 0 seals a block for
// each transaction and none without one, as the tests and e2e run it.
func devPeriod() uint64 {
	if v, err := strconv.ParseUint(strings.TrimSpace(os.Getenv("PARALLAX_DEV_PERIOD")), 10, 32); err == nil {
		return v
	}
	return devPeriodDefault
}

// devFunds is what the genesis gives the funded address: a million LAX.
var devFunds = new(big.Int).Mul(big.NewInt(1_000_000), big.NewInt(1e18))

// DevBuild reports whether the app runs as a development build: a backend
// built for it (devFeatures), run from `make dev` or the tests, which set
// PARALLAX_DEV in the environment. Release builds never offer the
// development chain, whatever their config or environment holds.
func DevBuild() bool { return devFeatures == "on" && os.Getenv("PARALLAX_DEV") == "1" }

// devFeatures is "on" in a backend built for development or the tests
// (make dev, make e2e: -X ...backend.devFeatures=on), and nothing in a
// release: there PARALLAX_DEV, which anyone starting the app can set,
// unlocks nothing (the development chain, profiles, DevGoroutines).
var devFeatures = ""

// profileName is a valid profile name: lower-case letters, digits and
// dashes, starting with a letter or digit, at most 32 long.
var profileName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// Profile is the development profile this app runs as (make dev
// PROFILE=<name>), or "" for the default one. A profile is a separate copy
// of the app's state, its config, wallet, contacts and logs in
// <user config>/Parallax-<name>, so two copies can run side by side, an
// online wallet and an offline signer, say. Release builds have no
// profiles, whatever their environment says.
func Profile() string {
	p := os.Getenv("PARALLAX_PROFILE")
	if !DevBuild() || !profileName.MatchString(p) {
		return ""
	}
	return p
}

// appDirName is the app's folder in the user's config directory: its own
// for a profile.
func appDirName() string {
	if p := Profile(); p != "" {
		return "Parallax-" + p
	}
	return "Parallax"
}

// devChain reports whether the node should run the development chain.
func devChain(g GUIConfig) bool { return g.DevChain && DevBuild() }

// nodeDataDir is the directory the node keeps its chain in: the configured
// one, or for the development chain a sibling of it per funded address, so
// a mainnet chain is never touched and changing the address starts a chain
// whose genesis funds it.
func nodeDataDir(g GUIConfig) string {
	if !devChain(g) {
		return g.DataDir
	}
	name := "default"
	if a := strings.TrimSpace(g.DevFundAddress); a != "" {
		name = strings.ToLower(util.HexToAddress(a).Hex())
	}
	return filepath.Join(filepath.Clean(g.DataDir)+"-dev", name)
}

// devFundAddress parses the address the genesis funds; zero when unset.
func devFundAddress(g GUIConfig) (util.Address, error) {
	s := strings.TrimSpace(g.DevFundAddress)
	if s == "" {
		return util.Address{}, nil
	}
	if !util.IsHexAddress(s) {
		return util.Address{}, fmt.Errorf("development chain: %q is not an address", s)
	}
	return util.HexToAddress(s), nil
}

// devGUIConfig rewrites the settings that would reach out of the private
// chain: no listening, no discovery, no bootstrap or pinned peers, no
// shared ancient store, no public stats.
func devGUIConfig(g GUIConfig) GUIConfig {
	g.DataDir = nodeDataDir(g)
	g.AncientDir = ""
	g.BlockInbound = true
	g.NoDiscovery = true
	g.Bootnodes = nil
	g.StaticPeers = nil
	g.TrustedPeers = nil
	g.ReportStats = false
	g.SyncMode = "full"
	return g
}

// applyDevChain finishes buildConfigs' configs for the development chain.
func applyDevChain(nodeCfg *node.Config, prlCfg *nodeconfig.Config) {
	nodeCfg.P2P.ListenAddr = ""
	nodeCfg.P2P.MaxPeers = 0
	nodeCfg.P2P.NoDiscovery = true
	nodeCfg.P2P.BootstrapNodes = nil
	nodeCfg.P2P.BootstrapNodesV2 = nil
	nodeCfg.P2P.DNSSeeds = nil

	prlCfg.NetworkId = devNetworkID
	prlCfg.SyncMode = downloader.FullSync
	prlCfg.ParallaxDiscoveryURLs = nil
	prlCfg.SnapDiscoveryURLs = nil
	// Mainnet's minimum, not --dev's 1 wei: it is also the price the fee
	// oracle suggests while blocks aren't full, so fees read as they will
	prlCfg.Miner.GasPrice = big.NewInt(chainparams.GWei)
}

// prepareDevChain readies a created stack for the development chain, as
// `parallaxd --dev` does: it unlocks the signer (made on first use, with no
// password) to seal with, and on a fresh data directory supplies the
// genesis, which pre-funds the signer and the configured address. An
// existing chain keeps the genesis it was made with, its block time set to
// devPeriod's.
func prepareDevChain(stack *node.Node, ks *keystore.KeyStore, g GUIConfig, prlCfg *nodeconfig.Config) error {
	fund, err := devFundAddress(g)
	if err != nil {
		return err
	}
	signer := ks.Accounts()
	if len(signer) == 0 {
		acc, err := ks.NewAccount("")
		if err != nil {
			return fmt.Errorf("development chain: create signer: %w", err)
		}
		signer = append(signer, acc)
	}
	if err := ks.Unlock(signer[0], ""); err != nil {
		return fmt.Errorf("development chain: unlock signer: %w", err)
	}
	prlCfg.Miner.Coinbase = signer[0].Address

	if util.FileExist(stack.ResolvePath("chaindata")) {
		return setDevPeriod(stack, devPeriod())
	}
	genesis := validation.DeveloperGenesisBlock(devPeriod(), devGasLimit, signer[0].Address)
	if fund != (util.Address{}) {
		genesis.Alloc[fund] = validation.GenesisAccount{Balance: new(big.Int).Set(devFunds)}
	}
	// The quantum-safe accounts' contracts, at the addresses the wallet
	// lists for this chain (pq.DevDeployments)
	code, err := pq.DevGenesis()
	if err != nil {
		return err
	}
	for addr, c := range code {
		genesis.Alloc[addr] = validation.GenesisAccount{Balance: new(big.Int), Code: c}
	}
	prlCfg.Genesis = genesis
	return nil
}

// setDevPeriod sets an existing development chain's block time: the
// clique period in the chain config stored with its genesis, which the
// node reads on start (the genesis block's hash doesn't cover it). The
// blocks sealed before keep their times; the next follows the new period.
func setDevPeriod(stack *node.Node, period uint64) error {
	db, err := stack.OpenDatabase("chaindata", 16, 16, "", false)
	if err != nil {
		return fmt.Errorf("development chain: open chain: %w", err)
	}
	defer db.Close()
	stored := rawdb.ReadCanonicalHash(db, 0)
	if stored == (util.Hash{}) {
		return nil
	}
	cfg := rawdb.ReadChainConfig(db, stored)
	if cfg == nil || cfg.Clique == nil || cfg.Clique.Period == period {
		return nil
	}
	clique := *cfg.Clique
	clique.Period = period
	cfg.Clique = &clique
	rawdb.WriteChainConfig(db, stored, cfg)
	return nil
}

// SetDevHold stops the development chain sealing blocks, or lets it seal
// again, so sent transactions wait in the pool as they would on mainnet
// between blocks for as long as needed: to see them pending, and to speed
// them up or cancel them. Letting go seals what waits into the next block. Not kept across
// restarts: the chain starts sealing again.
func (n *NodeController) SetDevHold(hold bool) error {
	n.mu.RLock()
	prl, dev := n.parallax, n.dev
	n.mu.RUnlock()
	if prl == nil {
		return ErrNodeStopped
	}
	if !dev {
		return fmt.Errorf("only the development chain can hold its blocks")
	}
	if hold {
		prl.StopMining()
		return nil
	}
	return prl.StartMining(1)
}
