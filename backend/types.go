// Copyright 2026 The Parallax Authors
// This file is part of the Parallax library.

package backend

import (
	"time"

	"github.com/ParallaxProtocol/parallax/v2/util"
)

// GUIVersion is the user-facing version of the desktop app: the release
// being worked towards. Release builds stamp in their git tag instead
// (Makefile); development builds (make dev) show this.
var GUIVersion = "1.0.0"

// GUIConfig is the persisted configuration that the wizard / settings screens
// edit. It is intentionally a flat struct so that it serialises to JSON
// without surprises.
type GUIConfig struct {
	Bootstrapped   bool   `json:"bootstrapped"`
	DataDir        string `json:"dataDir"`
	SyncMode       string `json:"syncMode"` // "snap" | "full"
	HTTPRPCEnabled bool   `json:"httpRpcEnabled"`
	HTTPRPCPort    int    `json:"httpRpcPort"`
	// BlockInbound, when true, disables NAT traversal so peers cannot dial
	// us. Stored as the negative ("block") so that the JSON zero value
	// (false = allow inbound) is the safe network-friendly default for
	// configs persisted before this field existed.
	BlockInbound bool   `json:"blockInbound"`
	MaxPeers     int    `json:"maxPeers"`
	Theme        string `json:"theme"` // "system" | "light" | "dark"
	// AvatarStyle is how addresses are pictured: "" or "jazzicon"
	// (MetaMask's default) | "blockies".
	AvatarStyle   string `json:"avatarStyle"`
	AutoStartNode bool   `json:"autoStartNode"`
	// DisableAnimations turns off CSS keyframes, motion/react transitions
	// and any decorative motion in the GUI. Useful on low-power systems
	// or for users who find the rolling figures and transitions distracting.
	DisableAnimations bool `json:"disableAnimations"`

	// EnableSmartFee turns on the Bitcoin Core-style smart fee estimator
	// in the gas-price oracle (fees.Config.EnableSmartFeeEstimator).
	// On by default for fresh installs — same default as the v2.0.0 CLI's
	// --gpo.smartfee flag. Requires a node restart to take effect because
	// the oracle is built once at protocol.New() time.
	EnableSmartFee bool `json:"enableSmartFee"`

	// ReportStats registers the prlstats service so the node reports its
	// status (block height, peer count, sync state, client version,
	// OS) to the public dashboard at status.parallaxprotocol.org under a
	// random name kept in the datadir — the same as a bare --prlstats on the
	// CLI. Off by default: the user turns it on in Settings. A config that
	// saved it on keeps it on. Requires a node restart: the service is
	// registered before stack.Start().
	ReportStats bool `json:"reportStats"`

	// Advanced (only meaningful when AdvancedUnlocked is true in the UI).
	DatabaseCacheMB  int `json:"databaseCacheMB"`
	TrieCleanCacheMB int `json:"trieCleanCacheMB"`
	TrieDirtyCacheMB int `json:"trieDirtyCacheMB"`
	SnapshotCacheMB  int `json:"snapshotCacheMB"`

	// StaticPeers and TrustedPeers are enode URLs the user added from the
	// peer list, re-applied at every node start: the daemon keeps neither
	// across restarts on its own. (Peers added by ip:port need no entry
	// here: the daemon's address book keeps those.)
	StaticPeers  []string `json:"staticPeers"`
	TrustedPeers []string `json:"trustedPeers"`

	// WalletDir is the folder the wallet was moved to, empty while it is
	// in the app's config folder (storage.go); WalletMovedFrom the folder
	// it left, until the app, restarted onto the copy, deletes the
	// original. Kept by the backend, as the peer lists are.
	WalletDir       string `json:"walletDir"`
	WalletMovedFrom string `json:"walletMovedFrom"`

	// The fields below mirror parallaxd's command-line flags, each named
	// after its flag. An empty string, nil pointer or false keeps the CLI's
	// default, so configs saved before a field existed behave exactly like
	// a bare `parallaxd`. Pointers are used where 0 is a meaningful value
	// of its own (0 = unlimited, 0 = disabled).

	// Node
	NodeName      string  `json:"nodeName"`      // --identity
	ArchiveMode   bool    `json:"archiveMode"`   // --gcmode archive
	TxLookupLimit *uint64 `json:"txLookupLimit"` // --txlookuplimit (0 = whole chain)
	NoSnapshot    bool    `json:"noSnapshot"`    // --snapshot=false (ignored under snap sync)
	AncientDir    string  `json:"ancientDir"`    // --datadir.ancient
	MinFreeDiskMB *int    `json:"minFreeDiskMB"` // --datadir.minfreedisk (0 = never stop)
	FDLimit       int     `json:"fdLimit"`       // --fdlimit (0 = the OS limit)
	NoPrefetch    bool    `json:"noPrefetch"`    // --cache.noprefetch
	Preimages     bool    `json:"preimages"`     // --cache.preimages

	// Network
	ListenPort      int      `json:"listenPort"`      // --port
	NATMode         string   `json:"natMode"`         // --nat: "" (any) | "upnp" | "pmp" | "extip"; BlockInbound means none
	ExternalIP      string   `json:"externalIp"`      // the address for --nat extip:<IP>
	MaxPendingPeers int      `json:"maxPendingPeers"` // --maxpendpeers (0 = default)
	NoDiscovery     bool     `json:"noDiscovery"`     // --nodiscover
	LegacyDiscovery string   `json:"legacyDiscovery"` // --legacy-discovery: "" (auto) | "on" | "off"
	NetRestrict     string   `json:"netRestrict"`     // --netrestrict, comma-separated CIDR masks
	Bootnodes       []string `json:"bootnodes"`       // --bootnodes, enode URLs or ip:port (empty = built-in)

	// Privacy (PIP-0007)
	Proxy            string   `json:"proxy"`            // --proxy, SOCKS5 ip:port
	OnionProxy       string   `json:"onionProxy"`       // --onion ("0" = no onion outbound)
	OnlyNet          []string `json:"onlyNet"`          // --onlynet: ipv4 | ipv6 | onion
	ProxyNoRandomize bool     `json:"proxyNoRandomize"` // --proxyrandomize=false
	NoListenOnion    bool     `json:"noListenOnion"`    // --listenonion=false
	TorControl       string   `json:"torControl"`       // --torcontrol
	TorPassword      string   `json:"torPassword"`      // --torpassword

	// Tor is the Tor switch (tor.go): every connection the app makes, the
	// node's peers and its own requests, goes through Tor, the one the app
	// ships or, with TorSystem or in a build without one, the one running
	// on this computer (at Proxy and TorControl, when they're set). It sets
	// the proxy, the control port and NAT for the node itself, and keeps
	// its listener to the onion service (applyTorRoute, flags.go); off by
	// default. Tor itself starts or stops as it's saved, the node goes
	// behind it as it restarts. TorOnionOnly has the node dial onion peers
	// only, as --onlynet onion
	Tor          bool `json:"tor"`
	TorOnionOnly bool `json:"torOnionOnly"`
	TorSystem    bool `json:"torSystem"`

	// RPC
	HTTPHost            string   `json:"httpHost"`            // --http.addr (empty = 127.0.0.1)
	HTTPAPIs            []string `json:"httpApis"`            // --http.api (empty = net, web3, eth, debug)
	HTTPCors            []string `json:"httpCors"`            // --http.corsdomain (empty = *)
	HTTPVirtualHosts    []string `json:"httpVhosts"`          // --http.vhosts (empty = localhost, 127.0.0.1)
	WSEnabled           bool     `json:"wsEnabled"`           // --ws
	WSHost              string   `json:"wsHost"`              // --ws.addr (empty = 127.0.0.1)
	WSPort              int      `json:"wsPort"`              // --ws.port (0 = 8546)
	WSAPIs              []string `json:"wsApis"`              // --ws.api (empty = net, web3, eth, debug)
	WSOrigins           []string `json:"wsOrigins"`           // --ws.origins (empty = *)
	GraphQL             bool     `json:"graphql"`             // --graphql
	IPCDisabled         bool     `json:"ipcDisabled"`         // --ipcdisable
	RPCGasCap           *uint64  `json:"rpcGasCap"`           // --rpc.gascap (0 = no cap)
	RPCTxFeeCap         *float64 `json:"rpcTxFeeCap"`         // --rpc.txfeecap, in LAX (0 = no cap)
	RPCPVMTimeoutSec    *int     `json:"rpcPvmTimeoutSec"`    // --rpc.pvmtimeout (0 = no timeout)
	RPCLogQueryLimit    *int     `json:"rpcLogQueryLimit"`    // --rpc.logquerylimit (0 = no limit)
	RPCBatchLimit       *int     `json:"rpcBatchLimit"`       // --rpc.batch-request-limit
	AllowUnprotectedTxs bool     `json:"allowUnprotectedTxs"` // --rpc.allow-unprotected-txs

	// Transaction pool
	TxPoolLocals       []string `json:"txPoolLocals"`       // --txpool.locals
	TxPoolNoLocals     bool     `json:"txPoolNoLocals"`     // --txpool.nolocals
	TxPoolPriceLimit   *uint64  `json:"txPoolPriceLimit"`   // --txpool.pricelimit, in wei
	TxPoolPriceBump    *uint64  `json:"txPoolPriceBump"`    // --txpool.pricebump, in percent
	TxPoolAccountSlots *uint64  `json:"txPoolAccountSlots"` // --txpool.accountslots
	TxPoolGlobalSlots  *uint64  `json:"txPoolGlobalSlots"`  // --txpool.globalslots
	TxPoolAccountQueue *uint64  `json:"txPoolAccountQueue"` // --txpool.accountqueue
	TxPoolGlobalQueue  *uint64  `json:"txPoolGlobalQueue"`  // --txpool.globalqueue
	TxPoolLifetimeMin  *int     `json:"txPoolLifetimeMin"`  // --txpool.lifetime, in minutes

	// Gas price oracle
	GPOBlocks      *int   `json:"gpoBlocks"`      // --gpo.blocks
	GPOPercentile  *int   `json:"gpoPercentile"`  // --gpo.percentile
	GPOMaxPrice    string `json:"gpoMaxPrice"`    // --gpo.maxprice, decimal wei
	GPOIgnorePrice string `json:"gpoIgnorePrice"` // --gpo.ignoreprice, decimal wei

	// Metrics. The daemon decides whether metrics are collected once, at
	// process start, from its argv (support/metrics init), so these take
	// effect on the next launch of the app: the shell passes --metrics and
	// --metrics.expensive to the backend when they are on.
	Metrics          bool   `json:"metrics"`          // --metrics
	MetricsExpensive bool   `json:"metricsExpensive"` // --metrics.expensive
	MetricsAddr      string `json:"metricsAddr"`      // --metrics.addr (empty = no HTTP endpoint)
	MetricsPort      int    `json:"metricsPort"`      // --metrics.port (0 = 6060)

	// Desktop
	LogLevel      int  `json:"logLevel"`      // --verbosity, 1 (error) to 5 (trace); 0 = info
	NoUpdateCheck bool `json:"noUpdateCheck"` // don't look for new releases in the background
	PreventSleep  bool `json:"preventSleep"`  // keep the computer awake while syncing
	Notifications bool `json:"notifications"` // desktop notifications: sync done, node stopped
	// ClearLogsOnStartup starts each run with an empty log; otherwise the
	// latest lines are kept across restarts (backend/logfile.go)
	ClearLogsOnStartup bool `json:"clearLogsOnStartup"`

	// AutoLockMinutes is how long the wallet stays unlocked with nothing
	// done in the app (session.go): 0 for the default, 15 minutes, which
	// configs saved before it existed load; -1 for as long as the app runs.
	// Sleeping or locking the screen locks it either way
	AutoLockMinutes int `json:"autoLockMinutes"`

	// Confirmations is how many blocks deep a transaction must be before
	// the wallet counts it final (docs/virtual-sphincsplus-spec.md §15): a quantum-safe
	// account's payments, cancels, activation and expiry, a restored
	// account's wait on its cancel, and how History labels a row until
	// then. It's the user's: pq.MinConfirmations to pq.MaxConfirmations
	// (ValidateConfig), with no floor of the wallet's own beneath it; 0 for
	// the default, pq.DefaultConfirmations (finalDepth)
	Confirmations int `json:"confirmations"`

	// MCPEnabled serves the node's chain data to AI assistants (Claude Code
	// and other MCP clients) on 127.0.0.1:MCPPort (mcp.go). Applied at once,
	// with no restart; off by default
	MCPEnabled bool `json:"mcpEnabled"`
	MCPPort    int  `json:"mcpPort"` // 0 = DefaultMCPPort
	// MCPAllow is what assistants may see and do in the app beyond the
	// chain (assistant.go)
	MCPAllow MCPAllow `json:"mcpAllow"`

	// OfflineSigner makes the whole app an air-gapped signer (offline.go):
	// the node never starts, no update check runs, and the wallet signs
	// requests from a watch-only wallet online. It takes effect on restart
	OfflineSigner bool `json:"offlineSigner"`
	// OfflineFeeCapWei is the most fee a signed request may pay, decimal
	// wei; empty is 1 LAX
	OfflineFeeCapWei string `json:"offlineFeeCapWei"`

	// PQRelayers are the relay services quantum-safe accounts' payments
	// go through when the account's gas key can't send them
	// (docs/virtual-sphincsplus-spec.md §12.2), tried in order, at most 8; https, or
	// http to an onion service or to this computer. Each is reached over
	// Tor when Tor is on, an onion service only then
	PQRelayers []string `json:"pqRelayers"`

	// PayRelays are the Nostr relays payment requests go through
	// (docs/payment-requests-spec.md §8.2): the accounts' inboxes are
	// announced and read there, at most 8; wss, or ws to an onion service.
	// Each account connects to each on a connection of its own, over Tor
	// when Tor is on, an onion relay only then
	PayRelays []string `json:"payRelays"`
	// PayPoW is the proof-of-work, in bits, the inboxes ask of a request
	// sent to them (§11.1); 0 for DefaultInboxPoW
	PayPoW int `json:"payPow"`
	// PayNotifyContactsOnly notifies only of requests from addresses in
	// the contacts (§11.2, whose default this is; the owner chose to
	// notify of every request unless asked); PayOnlyContacts drops the
	// others unread
	PayNotifyContactsOnly bool `json:"payNotifyContactsOnly"`
	PayOnlyContacts       bool `json:"payOnlyContacts"`
	// KeepRunning keeps the app running in the tray when its window
	// closes, so the node stays in sync and quantum-safe payments waiting
	// for a block keep going out (the desktop shell honours it only where
	// a tray shows): nil until the user chooses
	KeepRunning *bool `json:"keepRunning"`

	// Development builds only (make dev, devchain.go): run a private
	// `parallaxd --dev` chain instead of mainnet, its genesis funding
	// DevFundAddress
	DevChain       bool   `json:"devChain"`
	DevFundAddress string `json:"devFundAddress"`
}

// NodeDetails is the Overview's fuller picture of the running node: who it
// is, how the network reaches it, the chain and mempool as it sees them,
// and its storage. It costs more than NodeStatus (a fee estimate, a free
// space reading), so the frontend polls it less often. Zero-valued while
// the node is stopped. Amounts are decimal wei strings.
type NodeDetails struct {
	Running bool `json:"running"`

	// Identity
	NodeID        string `json:"nodeId"`
	Enode         string `json:"enode"` // empty in v2-only mode, where no persistent identity is dialable
	ClientName    string `json:"clientName"`
	DaemonVersion string `json:"daemonVersion"`
	// The Parallax client's version in parts: its number (2.1.3), its
	// label ("stable"), and its commit when known
	DaemonRelease string `json:"daemonRelease"`
	DaemonMeta    string `json:"daemonMeta"`
	DaemonCommit  string `json:"daemonCommit"`

	// Network
	ExternalIP     string `json:"externalIp"`
	ListenPort     int    `json:"listenPort"`
	InboundAllowed bool   `json:"inboundAllowed"`
	MaxPeers       int    `json:"maxPeers"`
	V2Only         bool   `json:"v2Only"` // the legacy (v1) handshake is refused

	// Chain
	TotalDifficulty  string `json:"totalDifficulty"`
	BlockRewardWei   string `json:"blockRewardWei"`
	NextHalvingBlock uint64 `json:"nextHalvingBlock"`
	BlocksToHalving  uint64 `json:"blocksToHalving"`

	// Mempool and fees
	TxPending        int    `json:"txPending"`
	TxQueued         int    `json:"txQueued"`
	TxBytes          uint64 `json:"txBytes"`          // the pool's size: its transactions' encoded bytes
	GasPriceWei      string `json:"gasPriceWei"`      // what eth_gasPrice would suggest now
	SmartFee         bool   `json:"smartFee"`         // the smart fee estimator is on
	SmartFeeWei      string `json:"smartFeeWei"`      // its estimate for SmartFeeTarget blocks; empty while it has none
	SmartFeeTarget   int    `json:"smartFeeTarget"`   // the confirmation target asked of it, in blocks
	SmartFeeBlocks   int    `json:"smartFeeBlocks"`   // blocks of data it has gathered: its warm-up
	SmartFeeFallback bool   `json:"smartFeeFallback"` // the estimate came from the legacy oracle

	// Storage
	DiskFreeBytes      uint64 `json:"diskFreeBytes"`
	DiskStopBelowBytes uint64 `json:"diskStopBelowBytes"` // the node stops itself below this much free space

	// Sync
	SyncModeConfigured string `json:"syncModeConfigured"`
	SyncModeActive     string `json:"syncModeActive"`
	ArchiveMode        bool   `json:"archiveMode"`
	SnapAccounts       uint64 `json:"snapAccounts"` // snap sync's state download, while it runs
	SnapStorage        uint64 `json:"snapStorage"`
	SnapBytes          uint64 `json:"snapBytes"`
	SnapHealing        uint64 `json:"snapHealing"` // trie nodes still to heal

	// Public status page
	StatsName string `json:"statsName"` // empty unless reporting
	StatsHost string `json:"statsHost"`
}

// NodeStatus is the high-level snapshot the dashboard polls.
type NodeStatus struct {
	Running       bool   `json:"running"`
	Syncing       bool   `json:"syncing"`
	CurrentBlock  uint64 `json:"currentBlock"`
	HighestBlock  uint64 `json:"highestBlock"`
	StartingBlock uint64 `json:"startingBlock"`
	Peers         int    `json:"peers"`
	ChainID       uint64 `json:"chainId"`
	NetworkID     uint64 `json:"networkId"`
	DataDir       string `json:"dataDir"`
	UptimeSeconds int64  `json:"uptimeSeconds"`
	DiskUsedBytes uint64 `json:"diskUsedBytes"`
	MemUsedBytes  uint64 `json:"memUsedBytes"`
	ClientVersion string `json:"clientVersion"`
	RPCEndpoint   string `json:"rpcEndpoint"` // empty if HTTP-RPC disabled
	// The running node's IPC endpoint, where tools attach: a socket in the
	// data directory, or on Windows a named pipe (ipc_windows.go ipcName);
	// empty while it runs without IPC
	IPCEndpoint string `json:"ipcEndpoint,omitempty"`
	// IPCTooLong is set while the node runs without the IPC it started
	// with on, its data directory's path too long for the socket (flags.go)
	IPCTooLong bool   `json:"ipcTooLong,omitempty"`
	DevChain   bool   `json:"devChain"`             // running the private development chain
	DevHeld    bool   `json:"devHeld"`              // the development chain holds its blocks back (SetDevHold)
	StartError string `json:"startError,omitempty"` // why the node's last start failed, until one succeeds
	// RestartPending is set while the running node waits on a restart for
	// a saved setting it reads only as it starts (nodeSettingsDiffer)
	RestartPending bool `json:"restartPending,omitempty"`
}

// NodeEvent is broadcast as the "node" event.
type NodeEvent struct {
	Kind    string      `json:"kind"`
	Payload interface{} `json:"payload,omitempty"`
}

// LogLine is one tailed log entry streamed to the frontend.
type LogLine struct {
	Timestamp int64  `json:"ts"`
	Level     string `json:"level"`
	Message   string `json:"msg"`
	// Source is "app" for what this app's own code logged (the wallet, the
	// updater, the setup), "node" for the Parallax client's
	Source string `json:"source"`
}

// PeerView is one row of the dashboard's peer list.
//
// The dashboard's compact view uses ID, Name, RemoteAddr, Inbound, Caps.
// The full Peers screen additionally consumes FullID, Enode, LocalAddr,
// Address, Network, MinPingMs, Trusted, Static, and Protocols
// (per-subprotocol metadata such as the peer's head hash and total
// difficulty for the prl protocol).
type PeerView struct {
	ID         string                 `json:"id"`     // 8-char short id
	FullID     string                 `json:"fullId"` // full hex node id
	Enode      string                 `json:"enode"`  // full enode:// URL
	Name       string                 `json:"name"`
	RemoteAddr string                 `json:"remoteAddr"`
	LocalAddr  string                 `json:"localAddr"`
	Address    string                 `json:"address,omitempty"` // dial target; empty for inbound
	Network    string                 `json:"network"`           // "ipv4" | "ipv6" | "onion"
	MinPingMs  float64                `json:"minPingMs,omitempty"`
	Inbound    bool                   `json:"inbound"`
	Trusted    bool                   `json:"trusted"`
	Static     bool                   `json:"static"`
	Caps       []string               `json:"caps"`
	Protocols  map[string]interface{} `json:"protocols,omitempty"`
}

// TxView is one row of the dashboard's recent-transactions table.
type TxView struct {
	Hash      string `json:"hash"`
	Block     uint64 `json:"block"`
	Timestamp int64  `json:"timestamp"`
	From      string `json:"from"`
	To        string `json:"to"` // empty for contract creation
	ValueWei  string `json:"valueWei"`
	GasUsed   uint64 `json:"gasUsed"` // gas the tx requested (limit)
	Kind      string `json:"kind"`    // "transfer" | "contract" | "call"
	// Cancel marks a cancel the wallet sent: a 0-LAX send to the account
	// itself in place of a waiting transaction (cancels.go)
	Cancel bool `json:"cancel,omitempty"`
}

// BlockView is one row of the dashboard's recent-blocks table.
type BlockView struct {
	Number     uint64 `json:"number"`
	Hash       string `json:"hash"`
	Timestamp  int64  `json:"timestamp"`
	TxCount    int    `json:"txCount"`
	GasUsed    uint64 `json:"gasUsed"`
	GasLimit   uint64 `json:"gasLimit"`
	SizeBytes  uint64 `json:"sizeBytes"`
	RewardWei  string `json:"rewardWei"` // base subsidy for this height
	Difficulty string `json:"difficulty"`
}

// AddressView summarises one wallet account for the Wallet page: its
// balance at the head, the newest page of its history, and what waits in
// the pool.
type AddressView struct {
	Address string `json:"address"`
	// BalanceWei is empty while the head state is unavailable (e.g. during
	// snap sync, before the state download completes).
	BalanceWei string `json:"balanceWei"`
	Nonce      uint64 `json:"nonce"`
	HeadBlock  uint64 `json:"headBlock"`
	HistoryPage
	// Pending are its transactions in the pool, not yet in a block: Block
	// and Timestamp are zero.
	Pending []TxView `json:"pending"`
}

// HistoryTx is one item of an account's history: a transaction from or to
// it, as its receipt has it, or a block it mined (Kind "mined", with no
// transaction hash).
type HistoryTx struct {
	Hash      string `json:"hash"` // empty for a mined block
	Block     uint64 `json:"block"`
	BlockHash string `json:"blockHash"`
	Index     uint32 `json:"index"` // the transaction's position in its block
	Timestamp int64  `json:"timestamp"`
	From      string `json:"from"` // empty for a mined block
	To        string `json:"to"`   // empty for a contract creation; the miner for a mined block
	// ValueWei is what moved: for a mined block, its reward and fees
	ValueWei string `json:"valueWei"`
	Kind     string `json:"kind"` // "transfer" | "contract" | "call" | "mined"
	Failed   bool   `json:"failed"`
	GasUsed  uint64 `json:"gasUsed"`
	FeeWei   string `json:"feeWei"` // what the sender paid; zero for a mined block
	// ContractAddress is the contract a creation made
	ContractAddress string `json:"contractAddress,omitempty"`
	// A mined block's reward, the fees its transactions paid the miner, and
	// the block from which the reward can be spent
	RewardWei string `json:"rewardWei,omitempty"`
	FeesWei   string `json:"feesWei,omitempty"`
	MaturesAt uint64 `json:"maturesAt,omitempty"`
	// Cancel marks a cancel the wallet sent (cancels.go)
	Cancel bool `json:"cancel,omitempty"`
	// Tokens are the token transfers to or from the account in the
	// transaction, read from its events (shown, not sent: W1)
	Tokens []HistoryToken `json:"tokens,omitempty"`
	// Paid is LAX a quantum-safe account's payment paid the account from
	// inside the account's call (historyPaid)
	Paid []HistoryReceived `json:"paid,omitempty"`
	// PQ is what a quantum-safe account's events say of the transaction
	// (docs/virtual-sphincsplus-spec.md §19.2): set when the account emitted any
	PQ *HistoryPQ `json:"pq,omitempty"`
}

// HistoryToken is one token transfer: an ERC-20 amount, an ERC-721 token
// or an ERC-1155 amount of a token id. Symbol and Decimals are what the
// token says of itself, when it answers: untrusted text. Any contract can
// say it moved anything (screenTokens): Unverified marks a transfer in a
// transaction the account didn't make, of a token it has never used
// itself, to be shown as such with the token's address. SuspectSymbol
// marks a token whose symbol imitates LAX's: Symbol is left empty.
type HistoryToken struct {
	Token         string `json:"token"`
	Standard      string `json:"standard"` // "erc20" | "erc721" | "erc1155"
	From          string `json:"from"`
	To            string `json:"to"`
	Amount        string `json:"amount"`            // base units; "1" for an ERC-721 token
	TokenID       string `json:"tokenId,omitempty"` // ERC-721 and ERC-1155
	Symbol        string `json:"symbol,omitempty"`
	Decimals      *uint8 `json:"decimals,omitempty"`
	Unverified    bool   `json:"unverified,omitempty"`
	SuspectSymbol bool   `json:"suspectSymbol,omitempty"`
}

// HistoryPQ is a quantum-safe account's part in a transaction: the
// intents it ran (outgoing) and what it received.
type HistoryPQ struct {
	Executions []HistoryExecution `json:"executions,omitempty"`
	Received   []HistoryReceived  `json:"received,omitempty"`

	// What the wallet's decoration reads (decoratePQHistory): the token
	// transfers in the transaction (markRefused), and the factory whose
	// AccountDeployed named the account in it, an activation
	moves    []tokenMove
	deployer util.Address
}

// HistoryExecution is one intent the account ran: its Executed event,
// what it paid its submitter (Refunded), and its calls when they're known.
type HistoryExecution struct {
	Nonce   uint64 `json:"nonce"`
	Digest  string `json:"digest"`
	Success bool   `json:"success"` // the batch's: a failed batch still pays its submitter
	Failure string `json:"failure,omitempty"`
	// FailureCode names a failure the app says in the user's language:
	// "callFailed" (FailedCall is the call's index, from 0) or
	// "reserveSpent" (the batch would have left less than the fee reserve)
	FailureCode string `json:"failureCode,omitempty"`
	FailedCall  *int   `json:"failedCall,omitempty"`
	// What it cost the account and who it paid: the submitter's payout
	FeeWei    string `json:"feeWei"`
	FeeTo     string `json:"feeTo"`
	FeePaid   bool   `json:"feePaid"`
	Submitter string `json:"submitter"` // the transaction's sender
	// Calls are decoded from the transaction when it calls execute
	// directly (Direct), else from the wallet's own record of the intent,
	// if it has one (Known)
	Calls  []HistoryCall `json:"calls"`
	Direct bool          `json:"direct"`
	Known  bool          `json:"known"`
	Cancel bool          `json:"cancel,omitempty"` // an empty batch: a cancel
}

// HistoryCall is one call of an intent's batch.
type HistoryCall struct {
	To       string `json:"to"`
	ValueWei string `json:"valueWei"`
	Data     string `json:"data,omitempty"` // 0x-prefixed, when it isn't a plain payment
	// Role is what the wallet knows it for: "payment", "feeReserve" (a
	// top-up of the account's own gas key) or "own" (another of the
	// wallet's accounts); "" when it isn't the wallet's
	Role string `json:"role,omitempty"`
	// Refused: a token transfer the token didn't make (no matching
	// Transfer event), though the call didn't revert
	Refused bool `json:"refused,omitempty"`
}

// HistoryReceived is LAX the account received (its Received event). LAX
// sent through the factory (an activation's funds) names the
// transaction's sender instead.
type HistoryReceived struct {
	From       string `json:"from"`
	ValueWei   string `json:"valueWei"`
	ViaFactory bool   `json:"viaFactory,omitempty"`
}

// HistoryPage is a page of an account's history, newest first.
type HistoryPage struct {
	Transactions []HistoryTx `json:"transactions"`
	// Next continues the history with the next older page; empty at its end
	Next string `json:"next"`
	// Complete is unset while the history index is still being built (or
	// couldn't be opened): older items than these may be missing until it
	// is. Indexing is set while it's being built, IndexedTo the block it
	// has reached.
	Complete  bool   `json:"complete"`
	Indexing  bool   `json:"indexing"`
	IndexedTo uint64 `json:"indexedTo"`
}

// ---------------------------------------------------------------------------
// Auto-update
// ---------------------------------------------------------------------------

// UpdateInfo describes an available update found on GitHub Releases.
type UpdateInfo struct {
	CurrentVersion string `json:"currentVersion"`
	LatestVersion  string `json:"latestVersion"`
	ReleaseURL     string `json:"releaseURL"` // HTML URL for "View release notes"
	AssetURL       string `json:"assetURL"`   // download URL for this OS/arch
	AssetName      string `json:"assetName"`
	AssetSize      int64  `json:"assetSize"` // bytes
	PublishedAt    string `json:"publishedAt"`
	// Releases are the notes of every release from the one running to the
	// latest, newest first: what updating brings
	Releases []ReleaseNotes `json:"releases"`
}

// ReleaseNotes is one release's notes, as written on GitHub, in Markdown.
type ReleaseNotes struct {
	Version     string `json:"version"`
	PublishedAt string `json:"publishedAt"`
	URL         string `json:"url"`
	Notes       string `json:"notes"`
}

// UpdateProgress is broadcast as the "update-progress" event.
type UpdateProgress struct {
	// Step is one of:
	//   downloading | verifying | extracting | ready | ready-manual | error
	//
	// "ready" means the new binary is staged in place and the app can be
	// restarted automatically. "ready-manual" means the artifact has been
	// opened (e.g. macOS DMG mounted in Finder) and the user has to finish
	// the install themselves.
	Step    string `json:"step"`
	Percent int    `json:"percent"` // 0-100 for downloading
	Detail  string `json:"detail"`
}

// maxAutoLockMinutes is the longest auto-lock time the app takes: a day.
const maxAutoLockMinutes = 24 * 60

// AutoLock is how long the wallet stays unlocked with nothing done, 0 for
// as long as the app runs.
func (g GUIConfig) AutoLock() time.Duration {
	switch {
	case g.AutoLockMinutes < 0:
		return 0
	case g.AutoLockMinutes == 0:
		return DefaultAutoLock
	default:
		return time.Duration(g.AutoLockMinutes) * time.Minute
	}
}

// ProcessGuard is what keeps the backend's memory, where passwords and
// keys pass, from being copied out of it (HardenProcess), as it stands.
type ProcessGuard struct {
	// No core dump is written if it crashes
	NoCoreDumps bool `json:"noCoreDumps"`
	// Other processes of the same user can't attach to it or read its memory (Linux, Windows; macOS signed with the hardened runtime)
	NoMemoryReads bool `json:"noMemoryReads"`
	// No code but Microsoft's can be loaded into it (Windows)
	SignedCodeOnly bool `json:"signedCodeOnly"`
}
