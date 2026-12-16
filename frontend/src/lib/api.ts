// Typed wrapper around the backend's App methods (app.go), which the
// Electron shell's preload script (desktop/src/preload.ts) exposes as
// window.parallax.

declare global {
  interface Window {
    parallax?: {
      call: (method: string, args: unknown[]) => Promise<unknown>;
      callCoded?: (method: string, args: unknown[]) => Promise<{ result?: unknown; error?: string; code?: string }>;
      on: (event: string, cb: (data: any) => void) => () => void;
      openExternal: (url: string) => Promise<void>;
      setTheme: (pref: "system" | "light" | "dark") => void;
      security: () => Promise<WindowSecurity>;
      openCoreIsolation: () => void;
      clearClipboardIf: (...secrets: string[]) => Promise<boolean>;
      loginItem: () => Promise<{ supported: boolean; enabled: boolean }>;
      setLoginItem: (on: boolean) => Promise<void>;
      keepAwake: (on: boolean) => void;
      setTray?: (cfg: { keep: boolean; open: string; quit: string; tip: string }) => void;
      trayAvailable?: () => Promise<boolean>;
      protectContent: (on: boolean) => void;
      saveBackup: (fileName: string, contents: string) => Promise<boolean>;
      exportContacts: (format: "json" | "csv", contents: string) => Promise<boolean>;
      pickHistoryPath: (fileName: string) => Promise<string | null>;
      saveSigningDoc: (fileName: string, contents: string) => Promise<boolean>;
      cameraAccess: () => Promise<boolean>;
      pickFolder: (title: string, start: string) => Promise<string | null>;
      platform: string;
    };
  }
}

/** How the window is kept apart from the system (desktop/src/preload.ts). */
export type WindowSecurity = {
  /** The renderer runs in Chromium's sandbox: no files, no system. */
  sandboxed: boolean;
  /** The page is kept apart from the preload script: it reaches the app only through window.parallax. */
  isolated: boolean;
  /** The packaged app, its binary's fuses flipped and its code sealed; not in development. */
  packaged: boolean;
};

/** How the backend guards what passes through it (app.go SecurityStatus). */
export type SecurityStatus = {
  /** No core dump is written if it crashes. */
  noCoreDumps: boolean;
  /** Other processes of the same user can't attach to it or read its memory (Linux, Windows). */
  noMemoryReads: boolean;
  /** No code but Microsoft's can be loaded into it (Windows). */
  signedCodeOnly: boolean;
  /** Passwords, phrases and keys are wiped from memory after each call that carries them. */
  secretErasing: boolean;
  /** The processor has a hardware random source the kernel mixes in (Linux; elsewhere not known). */
  hardwareRandom: boolean;
  /** Windows' Memory integrity (Core isolation) as it runs now; "" where there's none or it can't be read. */
  memoryIntegrity: "on" | "off" | "";
};

/** Open a URL in the user's default browser. */
export function openExternal(url: string) {
  if (window.parallax) window.parallax.openExternal(url);
  else window.open(url, "_blank", "noreferrer");
}

/**
 * beforeNodeStart is what must run before the node starts, whichever button
 * starts it: Settings saves the changes still waiting for a pause in the
 * typing, so the node starts with them rather than needing a restart.
 */
export const beforeNodeStart = new Set<() => Promise<void>>();

/**
 * CONFIG_UPDATED_EVENT is the window event dispatched whenever a new config
 * is saved, so what follows it (App's animations, theme, notifications and
 * keeping awake; the open settings) updates at once rather than on a timer.
 * It lives here, not in App: a module importing App would re-run the whole
 * app on a hot update during development.
 */
export const CONFIG_UPDATED_EVENT = "parallax:config-updated";

/**
 * onEvent subscribes to a backend event (logs, update-progress, node…)
 * and returns the unsubscribe function.
 */
export function onEvent<T = any>(event: string, cb: (data: T) => void): () => void {
  return window.parallax ? window.parallax.on(event, cb) : () => {};
}

/**
 * BackendError is a backend call's failure: its message, and its stable
 * code when it has one (backend/errcodes.go), which walletError says it
 * by.
 */
export class BackendError extends Error {
  constructor(
    message: string,
    readonly code?: string,
  ) {
    super(message);
    this.name = "BackendError";
  }
}

const call = async <T = any>(method: string, ...args: any[]): Promise<T> => {
  if (!window.parallax) {
    throw new Error(`backend method ${method} unavailable`);
  }
  if (!window.parallax.callCoded) return window.parallax.call(method, args) as Promise<T>;
  const res = await window.parallax.callCoded(method, args);
  if (res.error) throw new BackendError(res.error, res.code || undefined);
  return res.result as T;
};

export type GUIConfig = {
  bootstrapped: boolean;
  dataDir: string;
  syncMode: "snap" | "full";
  httpRpcEnabled: boolean;
  httpRpcPort: number;
  blockInbound: boolean;
  maxPeers: number;
  theme: "system" | "light" | "dark";
  /** How addresses are pictured; "" is Jazzicon. */
  avatarStyle: "" | "jazzicon" | "blockies";
  autoStartNode: boolean;
  disableAnimations: boolean;
  enableSmartFee: boolean;
  reportStats: boolean;
  databaseCacheMB: number;
  trieCleanCacheMB: number;
  trieDirtyCacheMB: number;
  snapshotCacheMB: number;
  /** Kept by the backend, which carries them over on save. */
  staticPeers?: string[] | null;
  trustedPeers?: string[] | null;
  /** Where the wallet was moved to, empty in the app's folder; where it left, until the move finishes. Kept by the backend too. */
  walletDir?: string;
  walletMovedFrom?: string;

  // The daemon's command-line flags (backend/types.go). An empty string,
  // null or false keeps the CLI default.
  nodeName: string;
  archiveMode: boolean;
  txLookupLimit: number | null;
  noSnapshot: boolean;
  ancientDir: string;
  minFreeDiskMB: number | null;
  fdLimit: number;
  noPrefetch: boolean;
  preimages: boolean;

  listenPort: number;
  natMode: "" | "upnp" | "pmp" | "extip";
  externalIp: string;
  maxPendingPeers: number;
  noDiscovery: boolean;
  legacyDiscovery: "" | "on" | "off";
  netRestrict: string;
  bootnodes: string[] | null;

  proxy: string;
  onionProxy: string;
  onlyNet: string[] | null;
  proxyNoRandomize: boolean;
  noListenOnion: boolean;
  torControl: string;
  torPassword: string;
  /** The Tor switch: everything the app sends goes through Tor (backend/tor.go). */
  tor: boolean;
  /** With it on, the node dials onion peers only. */
  torOnionOnly: boolean;
  /** Use the Tor running on this computer instead of the app's own. */
  torSystem: boolean;

  httpHost: string;
  httpApis: string[] | null;
  httpCors: string[] | null;
  httpVhosts: string[] | null;
  wsEnabled: boolean;
  wsHost: string;
  wsPort: number;
  wsApis: string[] | null;
  wsOrigins: string[] | null;
  graphql: boolean;
  ipcDisabled: boolean;
  rpcGasCap: number | null;
  rpcTxFeeCap: number | null;
  rpcPvmTimeoutSec: number | null;
  rpcLogQueryLimit: number | null;
  rpcBatchLimit: number | null;
  allowUnprotectedTxs: boolean;

  txPoolLocals: string[] | null;
  txPoolNoLocals: boolean;
  txPoolPriceLimit: number | null;
  txPoolPriceBump: number | null;
  txPoolAccountSlots: number | null;
  txPoolGlobalSlots: number | null;
  txPoolAccountQueue: number | null;
  txPoolGlobalQueue: number | null;
  txPoolLifetimeMin: number | null;

  gpoBlocks: number | null;
  gpoPercentile: number | null;
  gpoMaxPrice: string;
  gpoIgnorePrice: string;

  metrics: boolean;
  metricsExpensive: boolean;
  metricsAddr: string;
  metricsPort: number;

  // Desktop
  /** 1 (errors) to 5 (trace); 0 is the default, info. */
  logLevel: number;
  noUpdateCheck: boolean;
  preventSleep: boolean;
  notifications: boolean;
  /** Start each run with an empty log; otherwise the latest lines are kept across restarts. */
  clearLogsOnStartup: boolean;
  /** Minutes the wallet stays unlocked with nothing done: 0 for the default (15), -1 for as long as the app runs. */
  autoLockMinutes: number;

  /** Serve the node's chain data to AI assistants (MCP) on 127.0.0.1; applied at once. */
  mcpEnabled: boolean;
  /** The assistant server's port; 0 is 8549. */
  mcpPort: number;
  /** What assistants may see and do in the app, beyond the chain. */
  mcpAllow: MCPAllow;

  /** The whole app is an offline signer: no node, no update checks (takes effect on restart). */
  offlineSigner: boolean;
  /** The most fee a signed request may pay, decimal wei; empty is 1 LAX. */
  offlineFeeCapWei: string;
  /**
   * How many blocks deep a transaction must be before the wallet counts it
   * final (backend pq.DefaultConfirmations when 0): quantum-safe payments,
   * cancels, activations and expiry, and how History labels a row until then.
   */
  confirmations: number;
  /** Relay services for quantum-safe accounts' payments, in order (backend/pqrelay.go). */
  pqRelayers: string[] | null;
  /** Nostr relays for payment requests (docs/payment-requests-spec.md §8.2): wss://, or ws:// to an onion service; at most 8. */
  payRelays?: string[] | null;
  /** The proof-of-work, in bits, asked of a request sent to the inboxes; 0 for the default (20). */
  payPow?: number;
  /** Notify only of requests from contacts; every request shows on Payments all the same. */
  payNotifyContactsOnly?: boolean;
  payOnlyContacts?: boolean;
  /** Closing the window keeps the app running in the tray (where the desktop shows one); off until chosen. */
  keepRunning?: boolean | null;

  // Development builds only (make dev)
  /** Run a private `parallaxd --dev` chain instead of mainnet. */
  devChain: boolean;
  /** The address the development chain's genesis funds. */
  devFundAddress: string;
};

export type NodeStatus = {
  running: boolean;
  syncing: boolean;
  currentBlock: number;
  highestBlock: number;
  startingBlock: number;
  peers: number;
  chainId: number;
  networkId: number;
  dataDir: string;
  uptimeSeconds: number;
  diskUsedBytes: number;
  memUsedBytes: number;
  clientVersion: string;
  rpcEndpoint: string;
  /** Running the private development chain (make dev only). */
  devChain: boolean;
  /** The development chain holds its blocks back: what is sent waits in the pool. */
  devHeld: boolean;
  /** Why the node's last start failed, until one succeeds. */
  startError?: string;
  /** The running node's IPC endpoint (a socket, or a named pipe on Windows); absent while it runs without IPC. */
  ipcEndpoint?: string;
  /** The node runs without the IPC it started with on: its data directory's path is too long for the socket. */
  ipcTooLong?: boolean;
  /** The running node waits on a restart for a saved setting it reads only as it starts. */
  restartPending?: boolean;
};

/**
 * What the node takes of the computer (backend Usage): byte counts since
 * the app started (peers, disk), the CPU time it has used (seconds), and
 * the machine's CPU load and I/O wait as shares (0..1) of all its cores.
 * counted is false when the daemon isn't collecting metrics; cpuCounted
 * when the system wouldn't give the CPU time.
 */
export type Usage = {
  counted: boolean;
  inBytes: number;
  outBytes: number;
  diskReadBytes: number;
  diskWriteBytes: number;
  cpuCounted: boolean;
  cpuSeconds: number;
  cpuSystem: number;
  cpuWait: number;
  cores: number;
};

/** The Overview's fuller picture of the running node (backend NodeDetails). Amounts are decimal wei strings. */
export type NodeDetails = {
  running: boolean;
  nodeId: string;
  /** Empty in v2-only mode, where no persistent identity is dialable. */
  enode: string;
  clientName: string;
  daemonVersion: string;
  /** The Parallax client's version in parts: number, label ("stable"), commit (empty when unknown). */
  daemonRelease: string;
  daemonMeta: string;
  daemonCommit: string;
  externalIp: string;
  listenPort: number;
  inboundAllowed: boolean;
  maxPeers: number;
  v2Only: boolean;
  totalDifficulty: string;
  blockRewardWei: string;
  nextHalvingBlock: number;
  blocksToHalving: number;
  txPending: number;
  txQueued: number;
  /** The pool's size: its transactions' encoded bytes. */
  txBytes: number;
  gasPriceWei: string;
  smartFee: boolean;
  smartFeeWei: string;
  smartFeeTarget: number;
  smartFeeBlocks: number;
  smartFeeFallback: boolean;
  diskFreeBytes: number;
  diskStopBelowBytes: number;
  syncModeConfigured: string;
  syncModeActive: string;
  archiveMode: boolean;
  snapAccounts: number;
  snapStorage: number;
  snapBytes: number;
  snapHealing: number;
  statsName: string;
  statsHost: string;
};

/** One transaction waiting in the node's pool (backend MempoolTx). `to` is empty for a contract creation. */
export type MempoolTx = {
  hash: string;
  from: string;
  to: string;
  nonce: number;
  valueWei: string;
  gasPriceWei: string;
  gas: number;
  sizeBytes: number;
  dataBytes: number;
  type: number;
  /** Not minable yet: a nonce gap, or too little balance, holds it back. */
  queued: boolean;
};

/** A page of the pool: its totals, how many match the query, and the first of them. */
export type MempoolView = {
  pending: number;
  queued: number;
  matched: number;
  txs: MempoolTx[];
};

/** One entry of the node's ban list. Times are unix seconds. */
export type BanEntry = {
  subnet: string;
  createdAt: number;
  bannedUntil: number;
};

export type LogLine = {
  ts: number;
  level: string;
  msg: string;
  /** "app" for this app's own code (wallet, updater, setup), "node" for the Parallax client's. */
  source: "app" | "node";
};

export type PeerView = {
  id: string;
  fullId: string;
  enode: string;
  name: string;
  remoteAddr: string;
  localAddr: string;
  address?: string;
  network: string;
  minPingMs?: number;
  inbound: boolean;
  trusted: boolean;
  static: boolean;
  caps: string[];
  protocols?: Record<string, any>;
};

export type BlockView = {
  number: number;
  hash: string;
  timestamp: number;
  txCount: number;
  gasUsed: number;
  gasLimit: number;
  sizeBytes: number;
  rewardWei: string;
  difficulty: string;
};

export type TxView = {
  hash: string;
  block: number;
  timestamp: number;
  from: string;
  to: string;
  valueWei: string;
  gasUsed: number;
  kind: "transfer" | "contract" | "call";
  /** A cancel the wallet sent in place of a waiting transaction (backend/cancels.go). */
  cancel?: boolean;
};

/** A token transfer; symbol and decimals are what the token says of itself (untrusted, when it answers). */
export type HistoryToken = {
  token: string;
  standard: "erc20" | "erc721" | "erc1155";
  from: string;
  to: string;
  amount: string;
  tokenId?: string;
  symbol?: string;
  decimals?: number;
  /** In a transaction the account didn't make, of a token it never used itself: maybe not what it says it is (backend/history_read.go). */
  unverified?: boolean;
  /** Its symbol imitates LAX, so it is withheld (symbol is empty): name the token by its address. Unverified too. */
  suspectSymbol?: boolean;
};

export type HistoryPQ = { executions?: HistoryExecution[]; received?: HistoryReceived[] };

/** An intent a quantum-safe account ran: its batch's outcome, what it paid its submitter, and its calls when known. */
export type HistoryExecution = {
  nonce: number;
  digest: string;
  /** The batch's: a failed batch still pays its submitter. */
  success: boolean;
  failure?: string;
  /** Why the batch failed, for the app to say: one of its calls failed (failedCall, from 0), or it would have spent the fee reserve. */
  failureCode?: "callFailed" | "reserveSpent";
  failedCall?: number;
  feeWei: string;
  feeTo: string;
  feePaid: boolean;
  submitter: string;
  calls: HistoryCall[];
  /** Calls read from the transaction itself, or else from the wallet's own record (known). */
  direct: boolean;
  known: boolean;
  cancel?: boolean;
};

export type HistoryCall = {
  to: string;
  valueWei: string;
  data?: string;
  role?: "payment" | "feeReserve" | "own";
  /** A token transfer the token didn't make, though the call didn't fail. */
  refused?: boolean;
};

export type HistoryReceived = { from: string; valueWei: string; viaFactory?: boolean };

/** A quantum-safe account's balance against its history: what came with no event (backend/pqhistory.go). */
export type PQReconcile = { complete: boolean; block: number; otherWei: string };

/** Something to tell the user of a quantum-safe account, by its id. */
export type WalletPQEvent = {
  account: string;
  kind: "received" | "sent" | "final" | "failed";
  valueWei: string;
  other: string;
  block: number;
  hash: string;
};

/** Everything the node knows of one transaction (backend/txdetails.go). Amounts are decimal wei. */
export type TxDetails = {
  hash: string;
  status: "pending" | "success" | "failed";
  /** Zero while pending */
  block: number;
  blockHash: string;
  index: number;
  timestamp: number;
  from: string;
  /** Empty for a contract creation */
  to: string;
  contractAddress: string;
  valueWei: string;
  nonce: number;
  gasLimit: number;
  /** Zero while pending */
  gasUsed: number;
  /** The whole price per gas: Parallax has no base fee */
  gasPriceWei: string;
  /** What it paid; while pending, the most it can */
  feeWei: string;
  input: string;
  sizeBytes: number;
  logs: number;
};

/** A wallet account's transaction in a block, for the app's notifications. */
export type WalletTx = TxView & { failed: boolean };

/** One item of an account's history (backend/types.go HistoryTx): a transaction as its receipt has it, or a block it mined. Amounts are decimal wei. */
export type HistoryTx = {
  /** Empty for a mined block. */
  hash: string;
  block: number;
  blockHash: string;
  /** The transaction's position in its block. */
  index: number;
  timestamp: number;
  /** Empty for a mined block. */
  from: string;
  /** Empty for a contract creation; the miner for a mined block. */
  to: string;
  /** What moved: for a mined block, its reward and fees. */
  valueWei: string;
  kind: "transfer" | "contract" | "call" | "mined";
  failed: boolean;
  gasUsed: number;
  /** What the sender paid; empty while the block's receipts aren't downloaded. */
  feeWei: string;
  contractAddress?: string;
  /** A mined block's reward, the fees its transactions paid, and the block from which the reward can be spent. */
  rewardWei?: string;
  feesWei?: string;
  maturesAt?: number;
  /** A cancel the wallet sent in place of a waiting transaction (backend/cancels.go). */
  cancel?: boolean /** Token transfers to or from the account, from the transaction's events: shown, not sent. */;
  tokens?: HistoryToken[];
  /** LAX a quantum-safe account's payment paid the account from inside its call (backend/history_events.go). */
  paid?: HistoryReceived[];
  /** What a quantum-safe account's own events say of the transaction (backend/history_events.go). */
  pq?: HistoryPQ;
};

/** Making a quantum-safe account: from new words, or a phrase in the wallet (backend/pqaccount.go). */
export type PQCreateRequest = {
  words?: string;
  seedId?: string;
  passphrase?: string;
  confirmed?: boolean;
  name?: string;
};

/** How far a quantum-safe account's checks have come (the "pq-create" event, backend/pqaccount.go). */
export type PQCreateProgress = { stage: "signatures" | "dryRun"; done: number; total: number };

/** A quantum-safe account (backend/pqaccount.go). */
export type PQAccount = {
  id: string;
  name: string;
  seedId: string;
  index: number;
  state: "created" | "deploying" | "deployed" | "watch";
  address: string;
  /** Empty when the node can't tell. */
  balanceWei: string;
  /** A restore's dry run found it in the wallet already. */
  inWallet?: boolean;
  /** A restored account: "cancel" until anything pending is cancelled, "waiting" until that's final. */
  restore?: "cancel" | "waiting";
  /** What its fee reserve (a plain ECDSA address, outside its quantum-safe keys) holds; empty when the node can't tell. */
  feeReserveWei: string;
  /**
   * Its fee reserve's key sent what the wallet can't account for: the reserve
   * isn't used or topped up, payments go through relay services, until the
   * user trusts it again (pqTrustFeeReserve). takenOver: a payment's place
   * was taken by a transaction not signed here; unexpected: it sent
   * transactions that ran nothing of the account.
   */
  drained?: boolean;
  drainReason?: "takenOver" | "unexpected";
  /** Its fee reserve's address (a plain ECDSA key's), which pqFundReserve pays. */
  gasKey: string;
  /** The fee reserve wasn't funded with the activation, and nothing has funded it since. */
  reserveUnfunded?: boolean;
  /**
   * The fee reserve holds less than one payment's most fee at today's price:
   * payments go through a relay service, or, with none set up, can't go
   * (pq.err.feeReserve) until it's funded (pqFundReserve).
   */
  feeReserveLow?: boolean;
  /**
   * A transfer of the wallet's to the fee reserve (the activation's, or
   * pqFundReserve's) is on its way: kept and followed until it's final, sent
   * again should the pool lose it. pqFundReserve refuses meanwhile
   * (pq.err.reserveFull); while feeReserveLow is set too, it hasn't reached
   * a block yet. Also set while such a transfer given up on behind a gap in
   * its payer's transactions is still in this computer's node, where it may
   * still go through.
   */
  reserveFunding?: boolean;
  /**
   * With reserveFunding: that transfer was cancelled, and the cancel isn't
   * final yet. It most likely won't come, so it isn't shown as on its way;
   * but it may still win, so the reserve can't be funded again before then.
   * A payment the reserve can't pay goes through a relay service meanwhile.
   */
  reserveCancelling?: boolean;
  /**
   * With reserveFunding: that transfer was given up on behind a gap in its
   * payer's transactions and still waits in this computer's node. It isn't on
   * its way, but may still go through, so the reserve can't be funded again
   * until it has or is gone. A payment the reserve can't pay goes through a
   * relay service meanwhile.
   */
  reserveHeld?: boolean;
};

/** Whether a quantum-safe account can be removed now, and what goes out of sight with it (backend/pqremove.go). */
export type PQRemoval = {
  /**
   * Why it can't be removed now: a payment not in a block yet, its activation
   * not final yet, or its activation or fee-reserve transfer held in this
   * computer's node behind an earlier transaction of its payer's (held).
   */
  blocked?: "pending" | "activating" | "held";
  /** What its address holds; empty when the node can't tell. Removal isn't suggested while it holds anything. */
  balanceWei: string;
  /** What its fee reserve holds; empty when the node can't tell. */
  feeReserveWei: string;
};

/**
 * What the background signer or the accounts' engine tells
 * (backend/pqbackground.go): payments wait for an unlock, or payments
 * won't be made (why: expired, or another version of the payment went out
 * without them; their nonce, and what they would have paid).
 */
export type BackgroundEvent = {
  kind: "unlockToSend" | "paymentNotMade";
  account: string;
  reason?: "expired" | "replaced" | "failed";
  nonce?: number;
  calls?: PQCall[];
};

/** Restoring a phrase's quantum-safe accounts: one in the wallet, or typed back (backend/pqrestore.go). */
export type PQRestoreRequest = {
  seedId?: string;
  words?: string;
  passphrase?: string;
  /** Only look: what it would bring in, nothing stored. */
  dryRun?: boolean;
  /** The names the accounts it adds take, in the order the dry run found them. */
  names?: string[];
  /** The addresses of the new accounts to add, picked from the dry run; the others stay out. Absent, all come in. */
  pick?: string[];
};

/** What a restore found: the phrase's ERC-8499 fingerprint, and the accounts added or brought up to date. */
export type PQRestoreResult = { fingerprint: string; accounts: PQAccount[]; known: number };

/** What a payment from a quantum-safe account would cost (backend/pqsend.go). */
export type PQQuote = {
  maxFeeWei: string;
  typicalFeeWei: string;
  topUpWei?: string;
  maxValueWei: string;
  balanceWei: string;
  sufficient: boolean;
  /** One waits for its block: this goes out with the next. */
  queued: boolean;
  /** A cancel isn't final yet: nothing new goes out until it is. */
  blocked: boolean;
  /** What waiting payments may still take, at their most, and queued ones: the balance holds it. */
  committedWei: string;
  /** The fee reserve can't send it: priced through a relay service, at the most fee one may ask. */
  relayed: boolean;
  /** Neither the fee reserve nor a relay service can send it: none is set up. */
  noRoute: boolean;
  /**
   * A payment of this account's that relay services refused may still be
   * made: pqSend would refuse this one now (pq.err.refusedMayHaveRun).
   */
  refusedMayRun?: boolean;
  /** What the review shows as a standard send's (SendQuote): the price it goes out at, the policy price beside it. */
  gasPriceWei: string;
  suggestedPriceWei: string;
  /** The gas it reserves. */
  gasLimit: number;
  /** The most its network fee comes to: gasLimit × gasPriceWei, or maxFeeWei through a relay service. */
  feeWei: string;
  toContract: boolean;
  toSelf: boolean;
  /** With noRoute: the highest price the fee reserve could send it at, the price chosen being above it. */
  reserveMaxPriceWei?: string;
};

/**
 * A payment sent or queued. unsure: kept, then cut off as it went out (the
 * wallet locked, the time ran out, a relay service didn't answer): it may
 * be out, shows as waiting in Pending, and the wallet follows it. Success,
 * never to be sent again.
 */
export type PQSendResult = { queued: boolean; nonce: number; hash?: string; unsure?: boolean };

/** What activating a quantum-safe account by a payment from a standard account costs (backend/pqaccount.go). */
export type PQActivationQuote = {
  from: string;
  valueWei: string;
  /** The network's, the fee reserve's transfer among it. */
  feeWei: string;
  /** Goes to the account's fee reserve, which pays its network fees (a standard key's address). */
  reserveWei: string;
  totalWei: string;
  balanceWei: string;
  /** "0" when the balance can't carry even the least. */
  maxValueWei: string;
  minValueWei: string;
  sufficient: boolean;
};

/** An activation sent (pqActivateFrom). */
export type PQActivateResult = {
  hash: string;
  nonce: number;
  /**
   * The fee reserve's transfer wasn't sent. With no relay service set up the
   * account can't send until its reserve is funded (pqFundReserve); through a
   * relay service, its first payment tops the reserve up.
   */
  reserveUnfunded?: boolean;
  /** Kept, then cut off as it went to the node: it's followed and sent again all the same. */
  unsure?: boolean;
};

/** What funding a quantum-safe account's fee reserve from a standard account costs (backend/pqaccount.go). */
export type PQFundReserveQuote = {
  from: string;
  /** The fee reserve's address, which the transfer pays. */
  gasKey: string;
  /** What the reserve holds, what's on its way to it included. */
  reserveWei: string;
  /** What goes to it: one payment's float, less what it holds. */
  valueWei: string;
  feeWei: string;
  totalWei: string;
  balanceWei: string;
  sufficient: boolean;
};

/** What cancelling a waiting quantum-safe payment would cost (backend/pqsend.go). A cancel never tops the fee reserve up. */
export type PQCancelQuote = {
  /** The most the account pays for it: its reserve, with a relay service's fee at the most one may ask. */
  maxFeeWei: string;
  typicalFeeWei: string;
  balanceWei: string;
  /** The fee reserve can't send it: a relay service would. */
  relayed: boolean;
  /** Neither the fee reserve nor a relay service can send it. */
  noRoute: boolean;
  /** The balance, less what other waiting payments may take, covers maxFeeWei, and it can go out. */
  sufficient: boolean;
};

/** One nonce's payment, as sent from a quantum-safe account. */
export type PQIntent = {
  nonce: number;
  /** failed: its transaction didn't run and its deadline is past; sent again, the payment is signed at its nonce. */
  state: "pending" | "mined" | "final" | "expired" | "failed";
  calls: PQCall[];
  cancel: boolean;
  cancelling: boolean;
  success: boolean;
  block?: number;
  confirmations: number;
  maxFeeWei?: string;
  canSpeedUp: boolean;
  bumpReserve: boolean;
  txHash?: string;
  reorged: boolean;
  signed: number;
  /**
   * Names the record shown apart from any other at its nonce (an expired
   * one's nonce takes a record of its own later): what a payment not made
   * is put away by.
   */
  record: string;
  /** An intent not signed here used the nonce: the calls shown weren't paid by it (success is false). */
  foreign: boolean;
  /**
   * Payments signed at this nonce that weren't made and never will be, for
   * the user to send again: an expired one's (state "expired"), a failed
   * one's (state "failed"), or, once final, those only the nonce's other
   * versions carried.
   */
  notMade?: PQCall[];
};

/**
 * One payment of a quantum-safe account's. id names one not made
 * (PQIntent.notMade) within its record, staying the same as others come
 * off the list: what it's put away by. Absent for any other.
 */
export type PQCall = { to: string; valueWei: string; id?: string };

/**
 * A queued payment; stuck says why it couldn't go out on the engine's last
 * try: wouldFail, it alone would fail now (the others go without it);
 * noRoute, neither the fee reserve nor a relay service can send the queue.
 */
export type PQQueued = { id: string; to: string; valueWei: string; stuck?: PQStuck };
export type PQStuck = "noFunds" | "priceChanged" | "wouldFail" | "noRoute";

/** A notification kept across restarts, sealed with the wallet (backend/notices.go). */
export type KeptNotice = {
  kind: string;
  title: string;
  body: string;
  link?: string;
  /** Unix milliseconds. */
  at: number;
  read: boolean;
};

/** A page of an account's history, newest first. */
export type HistoryPage = {
  transactions: HistoryTx[];
  /** Continues with the next older page (walletHistory); empty at the history's end. */
  next: string;
  /** Unset while the history index is still being built: older items may be missing until it is. */
  complete: boolean;
  /** Set while the history index is being built; complete and indexing both unset, it couldn't be opened. */
  indexing: boolean;
  /** The block the history index has reached. */
  indexedTo: number;
};

/**
 * How many items of an account's history each of the History page's
 * filters shows, and the LAX received, sent (its fees left out) and mined
 * (backend HistoryStats). Complete is unset while a long history is still
 * being counted, over several calls, or while the index is being built.
 */
export type HistoryStats = {
  all: number;
  in: number;
  out: number;
  mined: number;
  failed: number;
  inWei: string;
  outWei: string;
  minedWei: string;
  /** The same of the "in", "out" and "mined" items from the call's since on. */
  since: HistoryWindow;
  /** What each item from since on changed the balance by, newest first. */
  moves: HistoryMove[];
  complete: boolean;
};

/**
 * What one item changed an account's balance by, and when (backend
 * HistoryMove): a mined block's reward only once it can be spent, from
 * maturesAt on.
 */
export type HistoryMove = { time: number; netWei: string; maturesAt?: number };

/** How many of the "in", "out" and "mined" items are from a time on, and the LAX they moved (backend HistoryWindow). */
export type HistoryWindow = {
  in: number;
  out: number;
  mined: number;
  inWei: string;
  outWei: string;
  minedWei: string;
};

/** What a page of history is read for (backend HistoryQuery): from a cursor or a block down, filtered, or with one counterparty. */
export type HistoryQuery = {
  address: string;
  /** The next of the page before; empty for the newest, or for atBlock. */
  cursor: string;
  filter: "" | "in" | "out" | "mined" | "failed";
  /** Only the transactions with this address; empty for all. */
  with: string;
  /** From this block down, when non-zero and there's no cursor. */
  atBlock: number;
};

/** Where a transaction searched for by hash is in an account's history (backend HistoryFind). */
export type HistoryFind = {
  found: boolean;
  /** Waiting in the pool, not in a block yet. */
  pending: boolean;
  /** Starts a page of history at it. */
  cursor: string;
  item: HistoryTx;
};

export type AddressView = HistoryPage & {
  address: string;
  /** Empty while the head state is unavailable (snap sync in progress). */
  balanceWei: string;
  nonce: number;
  headBlock: number;
  /** Its transactions in the pool, not yet in a block (block and timestamp are 0). */
  pending: TxView[];
};

// ---------------------------------------------------------------------------
// Wallet (backend/wallet.go)
// ---------------------------------------------------------------------------

export type WalletAccount = {
  /**
   * What the app knows the account by (selection, order, balances, keys):
   * its address for a standard account, a quantum-safe one's own ID, which
   * the PQ* methods take (backend/pqinfo.go).
   */
  id: string;
  kind: "standard" | "pq";
  /** EIP-55 checksummed; a quantum-safe account's from the start, before its activation too. */
  address: string;
  name: string;
  /** Its key is on an offline signer: sends from it are signing requests. */
  watchOnly: boolean;
  /** Saved to a backup, imported from elsewhere, or from a confirmed recovery phrase: not the only copy. */
  backedUp: boolean;
  /** Made from recovery phrase seedId, at seedPath; seedStandard when that is m/44'/60'/0'/0/seedIndex. */
  fromSeed: boolean;
  seedId: string;
  seedPath: string;
  seedIndex: number;
  seedStandard: boolean;
  /** The kind of hardware wallet whose key it is, at hardwarePath; "" for one whose key is here. */
  hardware: "" | HardwareKind;
  hardwarePath: string;
  /** The hardware wallet it is on (HardwareWalletInfo's id); "" until a device that holds it has said. */
  hardwareWallet: string;
  /** It signed a message here: its public key is out though it may never have sent. */
  signedMessage?: boolean;
  /** Set on a quantum-safe account: what the list tells of it; the rest is read with the pq* methods. */
  pq?: WalletPQ;
};

/** A quantum-safe account as the account list tells of it (backend/pqinfo.go). */
export type WalletPQ = {
  state: PQAccount["state"];
  /** Its place under its phrase. */
  index: number;
  /** A restored account that can't send yet: "cancel" until anything pending is cancelled, "waiting" until that's final. */
  restore?: "cancel" | "waiting";
};

/** A hardware wallet the wallet has accounts of: the wallet a device holds, told apart by the address it derives first. */
export type HardwareWalletInfo = {
  id: string;
  kind: HardwareKind;
  name: string;
  accounts: number;
};

// ---------------------------------------------------------------------------
// Hardware wallets (backend/hardware.go)
// ---------------------------------------------------------------------------

export type HardwareKind = "ledger" | "trezor";

/**
 * What a connected device is doing: ready to sign; locked behind its PIN;
 * a Ledger without its Ethereum app open; a Trezor One waiting for its PIN
 * (on the pad it shows) or its passphrase, typed here; waiting on the user
 * at the device; asked to sign and waiting there; one the system won't let
 * the app open; or failed.
 */
export type HardwareState = "ready" | "locked" | "app" | "pin" | "passphrase" | "confirm" | "busy" | "access" | "error";

export type HardwareDevice = {
  /** Tells the device apart while it stays plugged in. */
  id: string;
  kind: HardwareKind;
  state: HardwareState;
  /** Why, when the state is a failure: a wrong PIN, a device the app may not open. */
  error: string;
  /** On Linux, the app may not open it until its udev rules are installed (hardwareSetupUSB). */
  setupUsb: boolean;
  /** The hardware wallet it holds (HardwareWalletInfo's id), once it has said; "" until then. */
  wallet: string;
};

export type WalletInfo = {
  accounts: WalletAccount[];
  /** The selected account's id; empty when there are no accounts. */
  selected: string;
  keystoreDir: string;
  /** The wallet password is set; needsSetup when the keystore has keys but no password yet. */
  hasPassword: boolean;
  needsSetup: boolean;
  /** The wallet has a password and isn't unlocked: the lock screen shows (backend/session.go). */
  locked: boolean;
  /** The recovery phrases, in the order they were added. */
  seeds: SeedInfo[];
  /** The hardware wallets it has accounts of, in the order they were first seen. */
  hardwareWallets: HardwareWalletInfo[];
  /** What was found damaged as the wallet opened, and set aside or taken from its last good copy (backend/sealed.go). */
  damaged?: DamagedStore[];
  /** The order the user dragged the groups (by groupKey) and the accounts (by address) into; what neither lists follows. */
  groupOrder?: string[];
  accountOrder?: string[];
  /** Quantum-safe accounts can be made on the node's network; where they can't, no quantum-safe flow is offered. */
  pqAvailable: boolean;
};

/** A file of the wallet's that can be found damaged. */
export type DamagedStore = "vault" | "labels" | "contacts" | "requests" | "signed" | "pending" | "payrequests";

/** A recovery phrase as the app shows it: nothing secret. */
export type SeedInfo = {
  id: string;
  name: string;
  confirmed: boolean;
  hasPassphrase: boolean;
  accounts: number;
  /** The phrase owns quantum-safe accounts (backend/pqstore.go). */
  quantumSafe: boolean;
  /** A new phrase the quantum-safe create flow made here: no copy of it was typed anywhere else. */
  madeHere: boolean;
};

/** A recovery phrase made or shown: its words, its passphrase ("" for none), and the account made with it. */
export type SeedPhrase = { seedId: string; words: string[]; passphrase: string; account: WalletAccount };

/** Where wallets put accounts under a phrase: MetaMask's standard path, Ledger Live's, the legacy one. */
export type SeedScheme = "standard" | "ledgerlive" | "legacy";

/** An account a phrase holds, as a scan of it found. balanceWei is empty while the node can't read it. */
export type SeedCandidate = {
  scheme: SeedScheme;
  index: number;
  path: string;
  address: string;
  balanceWei: string;
  nonce: number;
  used: boolean;
  inWallet: boolean;
  /** At a quantum-safe account's ECDSA leg path (Ledger Live 98 to 100): it can't be picked. */
  reserved?: boolean;
};

/** An account picked from a scan of a phrase, and the name it takes (none if absent). */
export type SeedPick = { scheme: SeedScheme; index: number; name?: string };

/** An account's keystore file, still encrypted. */
export type WalletBackup = { fileName: string; keyfile: string };

/**
 * A parallax: payment link as the app shows it (docs/payment-requests-spec.md
 * §4). Amounts are decimal wei strings; amountWei is "" when it asks for none.
 * memo is made safe to show by the backend (§7.4): show it as plain text.
 */
export type PayURI = {
  uri: string;
  address: string;
  chainId: number;
  amountWei: string;
  /** Unix seconds; 0 when it has no expiry. */
  exp: number;
  id: string;
  memo: string;
  inbox: string;
  relays: string[];
  /** A request that can be matched (it has an id): else an address, with an amount or memo perhaps. */
  request: boolean;
  /** Past its expiry: shown, never paid (§9.3). */
  expired: boolean;
  /** Whether the requester was checked against its announced inbox (§4.5). */
  verification: "none" | "unverified" | "verified";
  /** A request delivered to one of the wallet's accounts: paying it moves it on (SendRequest.payFor). */
  incoming: boolean;
};

/** The incoming request a send pays: its id and the inbox it came from. */
export type PayFor = { id: string; sender: string };

/** A request for a payment to one of the wallet's accounts. */
export type PayURIRequest = {
  account: string;
  amountWei: string;
  expiresIn: number;
  memo: string;
  /** Who's asked: the request goes to their payment inbox too. Empty for a link alone. */
  payer?: string;
};

/** An account's payment inbox (backend/payrequests_inbox.go). */
export type InboxStatus = {
  account: string;
  kind: "keystore" | "hardware" | "pq" | "watch";
  state: "none" | "open" | "closed";
  inbox: string;
  /** When its announcement last reached a relay (unix seconds); 0 if never. */
  published: number;
  pow: number;
  /** Opening it publishes a signature by the account's own key, and so its public key. */
  exposes: boolean;
};

/** What the app is told as payment requests change (backend/payrequests_nostr.go). */
export type PayEvent = {
  kind: "request" | "paid" | "declined" | "cancelled" | "changed" | "fulfilled";
  id?: string;
  account?: string;
  contact?: boolean;
  /** A request fulfilled: the transaction that paid it, from whom, and the amount. */
  tx?: string;
  from?: string;
  amountWei?: string;
};

/** What waits on the Payments page: requests to answer, and the wallet's own paid since last seen. */
export type PayAttention = { incoming: number; fulfilled: number };

/** A transfer found paying a request's amount to its account (backend/payrequests_store.go). */
export type PayMatch = {
  tx: string;
  from: string;
  block: number;
  timestamp: number;
  /** "possible" to confirm, "late" (past the day after expiry), "pending" (in the pool); "" for the payment it's marked paid by. */
  kind: "" | "possible" | "late" | "pending";
};

/** A request to one of the wallet's accounts, delivered to its inbox and checked (docs/payment-requests-spec.md §7.3). */
export type IncomingRequest = {
  id: string;
  chain: number;
  /** The requester's account, which the payment goes to. */
  to: string;
  /** The wallet's account it asks to pay. */
  payer: string;
  amountWei: string;
  created: number;
  exp: number;
  /** Made safe to show by the backend: plain text. */
  memo: string;
  sender: string;
  received: number;
  state: "new" | "sending" | "paid" | "declined" | "dismissed" | "cancelled" | "expired";
  tx?: string;
  /** The wallet's account that paid it, once paid. */
  paidFrom?: string;
  /** The request as a parallax: link, which Send reads to pay it. */
  uri: string;
};

/** What became of a request the wallet made (docs/payment-requests-spec.md §10). */
export type PayRequestState = "open" | "paying" | "paid" | "settled" | "cancelled" | "expired" | "declined";

/** A request the wallet made, checked against the chain as it was read. */
export type PayRequest = {
  id: string;
  chain: number;
  /** The account it asks to be paid to. */
  to: string;
  payer?: string;
  amountWei: string;
  created: number;
  exp: number;
  memo: string;
  uri: string;
  cancelled?: boolean;
  paid?: PayMatch;
  rejected: string[];
  state: PayRequestState;
  /** Transfers that may be its payment, for the user to confirm or reject, while it isn't paid. */
  candidates: PayMatch[];
  /** Further transfers matching it once paid: shown, never hidden. */
  duplicates: PayMatch[];
  confirmations: number;
  /** The chain couldn't be read for it (the node off or syncing): as last known. */
  unchecked: boolean;
  /** Sent to its payer's inbox: their answers. */
  payerInbox?: string;
  declined?: boolean;
  /** The payer's paid message: a claim the chain decides. */
  claimed?: { tx: string; from: string };
  /** The payer says it's paid by a transaction the chain doesn't show paying it. */
  claimNotFound: boolean;
  /** Paid, and seen as paid on the Payments page: until then it counts on its badge. */
  paidSeen?: boolean;
};

/** What a send would cost, worked out by the node. Amounts are decimal wei strings. */
export type SendQuote = {
  from: string;
  to: string;
  valueWei: string;
  gasPriceWei: string;
  suggestedPriceWei: string;
  gasLimit: number;
  feeWei: string;
  totalWei: string;
  balanceWei: string;
  maxValueWei: string;
  sufficient: boolean;
  toContract: boolean;
  toSelf: boolean;
  chainId: number;
};

export type SendRequest = {
  from: string;
  to: string;
  valueWei: string;
  gasPriceWei: string;
  gasLimit: number;
  /** The incoming payment request it pays, if any: the backend checks it is exactly that. */
  payFor?: PayFor;
};

/**
 * A transaction sent. unsure (quantum-safe accounts' only): kept, then cut
 * off as it went out, so hash is empty: it may be out, and the wallet
 * follows it. Success, never to be sent again.
 */
export type SentTx = { hash: string; nonce: number; unsure?: boolean };

/** Speeding up resends a waiting transaction at a higher fee; cancelling sends 0 LAX to the account itself at its nonce. */
export type ReplaceKind = "speedUp" | "cancel";

/** What a speed-up or cancel costs (backend/wallet_replace.go). Amounts are decimal wei. */
export type ReplaceQuote = {
  kind: ReplaceKind;
  /** The waiting transaction it replaces. */
  hash: string;
  from: string;
  /** The replacement's recipient: the account itself for a cancel. */
  to: string;
  nonce: number;
  valueWei: string;
  gasLimit: number;
  oldPriceWei: string;
  gasPriceWei: string;
  oldFeeWei: string;
  feeWei: string;
  totalWei: string;
  balanceWei: string;
  sufficient: boolean;
};

export type ReplaceRequest = {
  from: string;
  hash: string;
  kind: ReplaceKind;
  gasPriceWei: string;
};

/** A transfer as both sides of offline signing show it (backend/offline.go). Amounts are decimal wei. */
export type OfflineTx = {
  id: string;
  /** The short form of id both screens show: 3FA2-91C0 */
  fingerprint: string;
  chainId: number;
  from: string;
  to: string;
  valueWei: string;
  nonce: number;
  gasLimit: number;
  gasPriceWei: string;
  maxFeeWei: string;
  totalWei: string;
  memo: string;
  createdAt: number;
};

/** A signing request: its document (the QR code's and the file's content) and what it says. */
export type SigningRequest = { doc: string; tx: OfflineTx };

/** A request on the signer, before signing. */
export type RequestReview = { tx: OfflineTx; conflict: boolean; signed: boolean };

/** What the signer hands back. */
export type SignedOffline = { doc: string; hash: string; tx: OfflineTx };

/** A signed transaction, checked before it is broadcast. */
export type SignedReview = {
  tx: OfflineTx;
  hash: string;
  /** It answers one of the wallet's own requests. */
  matched: boolean;
  warnings: ("priceLow" | "nonceGap" | "balanceLow")[];
};

/** A message and its signature (backend/message.go); signature is 0x with v 27/28. */
export type SignedMessage = {
  address: string;
  message: string;
  signature: string;
  id: string;
  fingerprint: string;
  /** The signed document, from the offline signer */
  doc?: string;
};

/** What verifying found: whether it is from the address, and who it is from. */
export type MessageCheck = { valid: boolean; recovered: string };

/** A message signing request for a watch-only account's offline signer. */
export type MessageRequest = {
  doc: string;
  id: string;
  fingerprint: string;
  from: string;
  message: string;
  createdAt: number;
};

/** A request the wallet follows until its transaction is in a block. */
export type PendingRequest = {
  doc: string;
  tx: OfflineTx;
  status: "waiting" | "broadcast" | "replaced" | "stale";
  txHash: string;
  sentAt: number;
  replaces: string;
};

export type OfflineRequestInput = {
  from: string;
  to: string;
  valueWei: string;
  gasPriceWei: string;
  gasLimit: number;
  memo: string;
};

/** A contact (backend/contacts.go). Times are Unix seconds; lastSentAt 0 until sent to. */
export type Contact = {
  id: string;
  name: string;
  /** EIP-55 checksummed */
  address: string;
  note: string;
  favorite: boolean;
  createdAt: number;
  updatedAt: number;
  lastSentAt: number;
};

export type ContactInput = { name: string; address: string; note: string };

/** What an import did; errors explains the first few invalid entries. */
export type ContactsImport = { added: number; skipped: number; invalid: number; errors: string[] };

/**
 * The wallet's errors the app says in the user's language, by the
 * backend's message (backend/wallet.go): the key is the i18n key.
 */
const WALLET_ERRORS: Record<string, string> = {
  "wallet: wrong password": "wallet.err.wrongPassword",
  "wallet: the wallet is locked": "wallet.err.locked",
  "wallet: the password must be at least 8 characters": "wallet.err.weakPassword",
  "wallet: the password must be at most 1024 characters": "wallet.err.longPassword",
  "wallet: no such account in this wallet": "wallet.err.unknownAccount",
  "wallet: this account is already in the wallet": "wallet.err.exists",
  "wallet: not a valid private key": "wallet.err.badKey",
  "wallet: not a valid keystore file": "wallet.err.badKeyfile",
  "wallet: not a valid recipient address": "wallet.err.badRecipient",
  "wallet: the recipient address fails its checksum": "wallet.err.badChecksum",
  "wallet: not a valid amount": "wallet.err.badAmount",
  "wallet: not a valid fee": "wallet.err.badFee",
  "wallet: the fee is below what the node suggests": "wallet.err.feeTooLow",
  "wallet: the node is not running": "wallet.err.nodeStopped",
  "wallet: the node is still syncing": "wallet.err.syncing",
  "wallet: the node has no peers to send the transaction to": "wallet.err.noPeers",
  "wallet: the balance does not cover the amount and the fee": "wallet.err.insufficient",
  "wallet: the recipient is now a contract: review the send again": "wallet.err.requote",
  "wallet: this recovery phrase is already in the wallet": "wallet.err.seedExists",
  "wallet: the accounts picked are already in the wallet": "wallet.err.accountsInWallet",
  "wallet: not a valid recovery phrase": "wallet.err.badMnemonic",
  "wallet: the passphrase is too long": "wallet.err.longPassphrase",
  "wallet: no such recovery phrase in this wallet": "wallet.err.unknownSeed",
  "wallet: the wallet has no password yet": "wallet.err.noPassword",
  "wallet: set the wallet password first": "wallet.err.needsSetup",
  "wallet: this account is watch-only: its key is on an offline signer": "wallet.err.watchOnly",
  "hardware: this build of the app can't reach USB devices": "hardware.err.unsupported",
  "hardware: connect the device that holds this account": "hardware.err.noDevice",
  "hardware: the device is no longer connected": "hardware.err.unknown",
  "hardware: the device connected doesn't hold this account": "hardware.err.mismatch",
  "hardware: the request was turned down on the device": "hardware.err.denied",
  "hardware: unlock the device first": "hardware.err.locked",
  "hardware: open the Ethereum app on the device": "hardware.err.appClosed",
  "hardware: the device isn't ready yet": "hardware.err.notReady",
  "hardware: the device is busy with another request": "hardware.err.busy",
  "hardware: wrong PIN": "hardware.err.pin",
  "hardware: the app isn't allowed to open the device": "hardware.err.access",
  "hardware: allow blind signing in the device's Ethereum app": "hardware.err.blind",
  "hardware: the USB access setup was cancelled": "hardware.err.setupCancelled",
  "hardware: no such hardware wallet in this wallet": "hardware.err.unknownWallet",
  "wallet: the transaction is no longer waiting: it is in a block or was replaced": "wallet.err.notWaiting",
  "wallet: the transaction is not sent from this account": "wallet.err.notYourTx",
  "history: the history is still being indexed": "wallet.history.err.partial",
  "history: not a valid transaction hash": "wallet.history.err.hash",
  "history: the export must be saved as a .csv file": "wallet.history.err.path",
  "offline: this app is an offline signer: it never goes online": "offline.err.signer",
  "offline: not a signing request": "offline.err.format",
  "offline: the signing request is from a newer version of the app": "offline.err.version",
  "offline: the signing request is for another network": "offline.err.chain",
  "offline: only plain LAX transfers can be signed": "offline.err.data",
  "offline: the signing request's gas is not valid": "offline.err.gas",
  "offline: the fee is above the signing fee cap": "offline.err.feeCap",
  "offline: the signing request does not match its fingerprint": "offline.err.tampered",
  "offline: the signing request is for an account this wallet doesn't hold": "offline.err.account",
  "offline: no such signing request": "offline.err.unknown",
  "offline: the memo is longer than 200 characters": "offline.err.memo",
  "offline: not a signed transaction": "offline.err.signedFormat",
  "offline: the signed transaction does not match its signing request": "offline.err.mismatch",
  "offline: the signed transaction is for another network": "offline.err.chain",
  "offline: the transaction is not signed by an account of this wallet": "offline.err.sender",
  "offline: this transaction's nonce has already been used": "offline.err.nonceUsed",
  "offline: signing requests are for watch-only accounts": "offline.err.notWatch",
  "offline: the signing fee cap must be more than 0 LAX": "offline.err.feeCapZero",
  "offline: this needs the node, which an offline signer never starts": "offline.err.signer",
  "message: the message must be 1 to 1024 bytes of text, without control characters": "message.err.text",
  "message: not a valid signature": "message.err.signature",
  "message: not a valid address": "message.err.address",
  "message: not a message signing request": "message.err.request",
  "message: not a signed message": "message.err.signed",
  "message: the message does not match its fingerprint": "message.err.tampered",
  "contacts: a contact needs a name of at most 64 characters": "contacts.err.name",
  "contacts: the note is longer than 500 characters": "contacts.err.note",
  "contacts: this address is already in your contacts": "contacts.err.exists",
  "contacts: another contact already has this name": "contacts.err.nameUsed",
  "contacts: no such contact": "contacts.err.unknown",
  "contacts: the contacts are full": "contacts.err.full",
  "contacts: not a contacts file": "contacts.err.file",
  "contacts: the contacts could not be opened": "contacts.err.unavailable",
  "wallet: this account's key is under a different password": "wallet.err.keyMismatch",
  "wallet: the password doesn't open every key in the wallet": "wallet.err.setupMismatch",
  "wallet: wrong password for the keystore file": "wallet.err.wrongFilePassword",
  "wallet: the wallet's folder is missing": "wallet.err.dirGone",
  "wallet: a sealed file is damaged or isn't this wallet's": "wallet.err.sealed",
  "storage: choose a folder by its full path": "storage.err.notAbs",
  "storage: choose a folder outside the one being moved": "storage.err.inside",
  "storage: the folder chosen already holds other files": "storage.err.notEmpty",
  "storage: the data is being moved or cleared": "storage.err.busy",
};

/** walletError says a wallet call's failure in the user's language when it is a known one. */
export function walletError(e: unknown, t: (key: string) => string): string {
  // By its code first: the English text below is the fallback for errors
  // the backend gives no code
  if (e instanceof BackendError && e.code) return t(e.code);
  const msg = e instanceof Error ? e.message : String(e);
  // Some carry what they are about after a colon: the address of a key
  const key = WALLET_ERRORS[msg] ?? WALLET_ERRORS[msg.replace(/: 0x[0-9a-fA-F]{40}$/, "")];
  if (key) return t(key);
  // Or a folder, kept in the message
  const at = msg.match(/^(.*?): (\/.*|[A-Za-z]:\\.*)$/);
  return at && WALLET_ERRORS[at[1]] ? `${t(WALLET_ERRORS[at[1]])} ${at[2]}` : msg;
}

/** Saves a signing request or signed transaction where the user picks; false if cancelled. */
export function saveSigningDoc(fileName: string, contents: string): Promise<boolean> {
  if (!window.parallax) return Promise.reject(new Error("unavailable"));
  return window.parallax.saveSigningDoc(fileName, contents);
}

/** Asks for the camera where the OS needs asking; whether it may be used. */
export function cameraAccess(): Promise<boolean> {
  return window.parallax?.cameraAccess ? window.parallax.cameraAccess() : Promise.resolve(true);
}

/** Saves exported contacts where the user picks; false if cancelled. */
export function exportContacts(format: "json" | "csv", contents: string): Promise<boolean> {
  if (!window.parallax) return Promise.reject(new Error("unavailable"));
  return window.parallax.exportContacts(format, contents);
}

/** Asks where to save an account's exported activity: a .csv path, or null if cancelled. */
export function pickHistoryPath(fileName: string): Promise<string | null> {
  if (!window.parallax) return Promise.reject(new Error("unavailable"));
  return window.parallax.pickHistoryPath(fileName);
}

/** Saves an account's encrypted keystore file where the user picks; false if cancelled. */
export function saveBackup(fileName: string, contents: string): Promise<boolean> {
  if (!window.parallax) return Promise.reject(new Error("unavailable"));
  return window.parallax.saveBackup(fileName, contents);
}

// ---------------------------------------------------------------------------
// Auto-update
// ---------------------------------------------------------------------------

export type UpdateInfo = {
  currentVersion: string;
  latestVersion: string;
  releaseURL: string;
  assetURL: string;
  assetName: string;
  assetSize: number;
  publishedAt: string;
  /** The notes of every release from the one running to the latest, newest first. */
  releases?: ReleaseNotes[];
};

/** One release's notes, as written on GitHub, in Markdown. */
export type ReleaseNotes = { version: string; publishedAt: string; url: string; notes: string };

/**
 * How the app answers an assistant's use of a feature: without asking, by
 * asking the user (allow once, always, or not), or not at all.
 */
export type MCPMode = "allow" | "ask" | "block";

/** What AI assistants may see, do, and ask for (each request approved in the app), feature by feature. */
export type MCPAllow = {
  nodeStatus: MCPMode;
  nodeLogs: MCPMode;
  wallet: MCPMode;
  contacts: MCPMode;
  /** Ask the public block explorer; restarts the assistant server. */
  explorer: boolean;
  /** Ask the public status page; restarts the assistant server. */
  statusPage: boolean;
  startNode: MCPMode;
  /** Lock the app; never unlock it, which takes the wallet password. */
  lockApp: MCPMode;
  // Requests: ask lets assistants ask (each request approved), block stops them
  stopNode: MCPMode;
  settings: MCPMode;
  /** Ask to turn Tor on or off, apart from the other settings. */
  tor: MCPMode;
  newAccounts: MCPMode;
  watchOnly: MCPMode;
  editContacts: MCPMode;
  sendTransactions: MCPMode;
};

/** A send an assistant asks for, as quoted when it asked. Amounts are decimal wei. */
export type TxProposal = {
  from: string;
  fromName: string;
  /** From a watch-only account: approving makes a signing request for the offline signer. */
  watchOnly: boolean;
  /** From a hardware wallet account: approving has the device sign, once confirmed there, with no password. */
  hardware?: HardwareKind;
  to: string;
  /** Who the address is to the wallet: one of its accounts, a contact, or never seen. */
  recipient: "own" | "contact" | "new";
  toName?: string;
  toContract: boolean;
  valueWei: string;
  gasPriceWei: string;
  gasLimit: number;
  feeWei: string;
  totalWei: string;
  balanceWei: string;
};

/** One setting an assistant asks to change, values as JSON. */
export type SettingChange = {
  key: string;
  label: string;
  from: unknown;
  to: unknown;
  /** When it takes effect: now, on the node's restart, or on the app's. */
  applies: "now" | "node" | "app";
  /** Opens the node to other programs, or shares something about it. */
  sensitive: boolean;
};

/** Something an AI assistant asked the app to do, waiting on the user. */
export type AssistantRequest = {
  id: string;
  kind: "stopNode" | "settings" | "newAccount" | "watchOnly" | "contact" | "transaction" | "permission";
  /** The assistant's own words: shown as theirs, never the app's. */
  reason: string;
  created: number;
  expires: number;
  status: "pending" | "approved" | "rejected" | "expired" | "failed";
  result: string;
  changes?: SettingChange[];
  account?: { name: string; seedId?: string; seedName?: string };
  watch?: { name: string; address: string };
  contact?: { id?: string; name: string; address: string; note: string; previous?: Contact };
  transaction?: TxProposal;
  /** A permission prompt: the feature a tool needs, and the tool. */
  permission?: {
    feature: keyof MCPAllow;
    tool: string;
    /** Asked to start the node a tool needs. */ nodeStopped?: boolean;
  };
};

/** The AI assistant (MCP) server, and how to connect to it. */
export type MCPStatus = {
  enabled: boolean;
  running: boolean;
  /** Where assistants connect, while enabled. */
  url: string;
  /** The bearer token assistants send, while enabled. */
  token: string;
  /** Why it isn't running, such as its port being taken. */
  error: string;
  tools: string[] | null;
  /** The assistants connected now, as they name themselves ("Claude Code"), one per connection. */
  clients: string[] | null;
};

/** A tool call an assistant is making now, as the assistant bar shows it at work. */
export type MCPActivity = {
  tool: string;
  client: string;
  /** The block a wait_for_new_block call waits for, when it names one. */
  block?: number;
};

/** The Tor switch and how Tor is doing (backend/tor.go). */
export type TorStatus = {
  enabled: boolean;
  onionOnly: boolean;
  /** This build ships a Tor of its own. */
  bundled: boolean;
  /** The Tor running on this computer is used instead. */
  system: boolean;
  /** The version of the Tor the app ships ("0.4.9.14"), empty without one. */
  version?: string;
  state: "off" | "starting" | "ready" | "failed";
  /** Tor's bootstrap, 0 to 100 (the app's own Tor only). */
  progress: number;
  summary: string;
  reason: "" | "notFound" | "exited" | "start";
  error: string;
  socks: string;
  /** The node's onion address while its onion service is up. */
  onion: string;
  nodeRunning: boolean;
  /** The running node went behind Tor as it started: one started before Tor was turned on goes behind it as it restarts. */
  nodeBehind: boolean;
};

export type UpdateProgress = {
  step: "downloading" | "verifying" | "extracting" | "ready" | "ready-manual" | "error";
  percent: number;
  detail: string;
};

/** A move's progress (backend/storage.go), as the "storage-progress" event: the bytes copied of the total. */
export type StorageProgress = { store: "node" | "wallet"; done: number; total: number };

/** Asks for a folder, the picker opened at start (a folder there now); null if cancelled or outside the app. */
export function pickFolder(title: string, start = ""): Promise<string | null> {
  return window.parallax?.pickFolder ? window.parallax.pickFolder(title, start) : Promise.resolve(null);
}

export const api = {
  bootstrapNeeded: () => call<boolean>("BootstrapNeeded"),
  saveBootstrap: (cfg: GUIConfig) => call<void>("SaveBootstrap", cfg),
  getConfig: () => call<GUIConfig>("GetConfig"),
  securityStatus: () => call<SecurityStatus>("SecurityStatus"),
  updateConfig: (cfg: GUIConfig) => call<void>("UpdateConfig", cfg),

  mcpStatus: () => call<MCPStatus>("MCPStatus"),
  mcpResetToken: () => call<MCPStatus>("MCPResetToken"),
  /** Stops the tool call the assistant bar shows; the assistant is told the user cancelled it. */
  mcpCancel: () => call<boolean>("MCPCancel"),
  assistantRequests: () => call<AssistantRequest[]>("AssistantRequests"),
  /** password is the wallet's, for a request that makes an account. */
  assistantApprove: (id: string, password: string) => call<AssistantRequest>("AssistantApprove", id, password),
  assistantReject: (id: string) => call<void>("AssistantReject", id),
  /** Answers a permission prompt: once (this assistant's connection) or always. */
  assistantAllow: (id: string, always: boolean) => call<AssistantRequest>("AssistantAllow", id, always),

  torStatus: () => call<TorStatus>("TorStatus"),

  startNode: async () => {
    await Promise.all([...beforeNodeStart].map((f) => f().catch(() => {})));
    return call<void>("StartNode");
  },
  stopNode: () => call<void>("StopNode"),
  nodeStatus: () => call<NodeStatus>("NodeStatus"),
  nodeDetails: () => call<NodeDetails>("NodeDetails"),
  nodeUsage: () => call<Usage>("NodeUsage"),
  mempool: (query: string, limit: number) => call<MempoolView>("Mempool", query, limit),

  // Peer management: targets are enode URLs or ip:port; bans take an IP, a CIDR or a host:port
  addPeer: (target: string) => call<void>("AddPeer", target),
  disconnectPeer: (target: string) => call<void>("DisconnectPeer", target),
  setPeerTrusted: (enode: string, trusted: boolean) => call<void>("SetPeerTrusted", enode, trusted),
  banPeer: (subnet: string, seconds: number) => call<void>("BanPeer", subnet, seconds),
  unbanPeer: (subnet: string) => call<void>("UnbanPeer", subnet),
  clearBanned: () => call<void>("ClearBanned"),
  banned: () => call<BanEntry[]>("Banned"),
  peers: () => call<PeerView[]>("Peers"),
  recentBlocks: (n: number) => call<BlockView[]>("RecentBlocks", n),
  recentTransactions: (n: number) => call<TxView[]>("RecentTransactions", n),

  // Wallet. The password travels to the backend only: to unlock the wallet,
  // which keeps it for the actions that sign or add keys until it locks
  // (backend/session.go), and for the few that ask for it again
  walletInfo: () => call<WalletInfo>("WalletInfo"),
  walletUnlock: (password: string) => call<void>("WalletUnlock", password),
  walletLock: () => call<void>("WalletLock"),
  /** The user is at the app: puts off the auto-lock. */
  walletTouch: () => call<void>("WalletTouch"),
  walletSelect: (address: string) => call<void>("WalletSelect", address),
  walletRename: (address: string, name: string) => call<void>("WalletRename", address, name),
  /** Keeps the order the account switcher's groups and accounts were dragged into. */
  walletSetOrder: (groups: string[], accounts: string[]) => call<void>("WalletSetOrder", groups, accounts),
  walletCreate: (name: string) => call<WalletAccount>("WalletCreate", name),
  walletImportPrivateKey: (name: string, key: string) => call<WalletAccount>("WalletImportPrivateKey", name, key),
  /** filePassword is the keystore file's own. */
  walletImportKeyfile: (name: string, keyJSON: string, filePassword: string) =>
    call<WalletAccount>("WalletImportKeyfile", name, keyJSON, filePassword),
  walletSetupPassword: (password: string) => call<void>("WalletSetupPassword", password),
  walletChangePassword: (oldPassword: string, newPassword: string) =>
    call<void>("WalletChangePassword", oldPassword, newPassword),
  walletCreateSeed: (name: string, passphrase: string) => call<SeedPhrase>("WalletCreateSeed", name, passphrase),
  walletNewSeedWords: (count: 12 | 24) => call<string[]>("WalletNewSeedWords", count),
  walletCreateSeedWords: (name: string, words: string, passphrase: string, confirmed: boolean) =>
    call<WalletAccount>("WalletCreateSeedWords", name, words, passphrase, confirmed),
  walletScanSeed: (words: string, passphrase: string, scheme: SeedScheme, from: number, count: number) =>
    call<SeedCandidate[]>("WalletScanSeed", words, passphrase, scheme, from, count),
  walletImportSeed: (name: string, words: string, passphrase: string, picks: SeedPick[]) =>
    call<WalletAccount>("WalletImportSeed", name, words, passphrase, picks),
  walletScanWalletSeed: (seedId: string, scheme: SeedScheme, from: number, count: number) =>
    call<SeedCandidate[]>("WalletScanWalletSeed", seedId, scheme, from, count),
  walletAddSeedAccounts: (seedId: string, picks: SeedPick[]) =>
    call<WalletAccount>("WalletAddSeedAccounts", seedId, picks),
  walletDeriveAccount: (seedId: string, name: string) => call<WalletAccount>("WalletDeriveAccount", seedId, name),
  walletRevealSeed: (seedId: string, password: string) => call<SeedPhrase>("WalletRevealSeed", seedId, password),
  walletConfirmSeed: (seedId: string) => call<void>("WalletConfirmSeed", seedId),
  walletRenameSeed: (seedId: string, name: string) => call<void>("WalletRenameSeed", seedId, name),
  walletRemoveSeed: (seedId: string, password: string) => call<void>("WalletRemoveSeed", seedId, password),
  walletBackup: (address: string) => call<WalletBackup>("WalletBackup", address),
  walletMarkBackedUp: (address: string) => call<void>("WalletMarkBackedUp", address),
  walletRemove: (address: string, password: string) => call<void>("WalletRemove", address, password),
  /** Copies the wallet into the folder chosen and restarts the app onto it; where it went. */
  walletMove: (chosen: string) => call<string>("WalletMove", chosen),
  walletWipe: (password: string) => call<void>("WalletWipe", password),
  walletDismissDamaged: () => call<void>("WalletDismissDamaged"),
  walletSummary: (address: string) => call<AddressView>("WalletSummary", address),
  walletNotices: () => call<KeptNotice[]>("WalletNotices"),
  /** Which of addresses are activated quantum-safe accounts, anyone's, checksummed. */
  quantumSafeAddresses: (addresses: string[]) => call<string[]>("QuantumSafeAddresses", addresses),
  pqNewWords: () => call<string[]>("PQNewWords"),
  pqAvailable: () => call<boolean>("PQAvailable"),
  pqCreate: (req: PQCreateRequest) => call<PQAccount>("PQCreate", req),
  pqRestore: (req: PQRestoreRequest) =>
    call<PQRestoreResult>("PQRestore", { seedId: "", words: "", passphrase: "", ...req }),
  pqCancelPending: (id: string) => call<SentTx>("PQCancelPending", id),
  pqRemoval: (id: string) => call<PQRemoval>("PQRemoval", id),
  pqRemove: (id: string, password: string) => call<void>("PQRemove", id, password),
  pqAccounts: () => call<PQAccount[]>("PQAccounts"),
  pqActivationNeeded: (id: string) => call<string>("PQActivationNeeded", id),
  pqActivationQuote: (id: string, from: string, amountWei: string) =>
    call<PQActivationQuote>("PQActivationQuote", id, from, amountWei),
  /** maxTotalWei: the reviewed quote's totalWei; "" for no bound. A dearer activation fails with pq.err.priceChanged. */
  pqActivateFrom: (id: string, from: string, amountWei: string, maxTotalWei = "") =>
    call<PQActivateResult>("PQActivateFrom", id, from, amountWei, maxTotalWei),
  pqFundReserveQuote: (id: string, from: string) => call<PQFundReserveQuote>("PQFundReserveQuote", id, from),
  /**
   * maxTotalWei: the reviewed quote's totalWei; "" for no bound. Fails with
   * pq.err.reserveFull, pq.err.reserveDrained or pq.err.priceChanged.
   */
  pqFundReserve: (id: string, from: string, maxTotalWei = "") => call<SentTx>("PQFundReserve", id, from, maxTotalWei),
  /** gasPriceWei: the price chosen on the Send page; "" for the policy price. */
  pqQuote: (id: string, to: string, valueWei: string, gasPriceWei = "") =>
    call<PQQuote>("PQQuote", id, to, valueWei, gasPriceWei),
  /** maxFeeWei: the reviewed quote's maxFeeWei; "" for no bound. gasPriceWei as pqQuote's. */
  pqSend: (id: string, to: string, valueWei: string, maxFeeWei = "", gasPriceWei = "", payFor: PayFor | null = null) =>
    call<PQSendResult>("PQSend", id, to, valueWei, maxFeeWei, gasPriceWei, payFor),
  pqReconcile: (id: string) => call<PQReconcile>("PQReconcile", id),
  pqIntents: (id: string) => call<{ intents: PQIntent[]; queue: PQQueued[] }>("PQIntents", id),
  pqUnqueue: (id: string, queueId: string) => call<void>("PQUnqueue", id, queueId),
  pqSpeedUp: (id: string, nonce: number) => call<SentTx>("PQSpeedUp", id, nonce),
  /** Prices cancelling the waiting payment at nonce, as pqCancel would send it. */
  pqCancelQuote: (id: string, nonce: number) => call<PQCancelQuote>("PQCancelQuote", id, nonce),
  /** maxFeeWei: the cancel quote's maxFeeWei; "" for no bound. A dearer cancel fails with pq.err.priceChanged. */
  pqCancel: (id: string, nonce: number, maxFeeWei = "") => call<SentTx>("PQCancel", id, nonce, maxFeeWei),
  pqTrustFeeReserve: (id: string) => call<void>("PQTrustFeeReserve", id),
  walletSaveNotices: (list: KeptNotice[]) => call<void>("WalletSaveNotices", list),
  walletHistory: (q: HistoryQuery) => call<HistoryPage>("WalletHistory", q),
  walletHistoryStats: (address: string, since = 0) => call<HistoryStats>("WalletHistoryStats", address, since),
  walletFindTx: (address: string, hash: string) => call<HistoryFind>("WalletFindTx", address, hash),
  /** The newest block mined at or before t (Unix seconds). */
  historyBlockAt: (t: number) => call<number>("HistoryBlockAt", t),
  /** Writes the history q asks for (its cursor and atBlock aside) to path as CSV; the rows written. Progress comes as "history-export" events. */
  walletExportHistory: (q: HistoryQuery, path: string, names: Record<string, string>) =>
    call<number>("WalletExportHistory", q, path, names),
  /** Every wallet account's balance at the head, in wei by checksummed address. */
  walletBalances: () => call<Record<string, string>>("WalletBalances"),
  walletAddWatchOnly: (name: string, address: string) => call<WalletAccount>("WalletAddWatchOnly", name, address),
  walletRemoveWatchOnly: (address: string) => call<void>("WalletRemoveWatchOnly", address),
  walletRemoveHardware: (address: string) => call<void>("WalletRemoveHardware", address),
  walletRenameHardware: (id: string, name: string) => call<void>("WalletRenameHardware", id, name),
  hardwareDevices: () => call<HardwareDevice[]>("HardwareDevices"),
  /** A Trezor One's PIN (the pad's positions, 1–9) or passphrase; returns at once, the state tells how it went. */
  hardwareUnlock: (id: string, secret: string) => call<void>("HardwareUnlock", id, secret),
  hardwareScan: (id: string, scheme: SeedScheme, from: number, count: number) =>
    call<SeedCandidate[]>("HardwareScan", id, scheme, from, count),
  hardwareAddAccounts: (id: string, picks: SeedPick[]) => call<WalletAccount>("HardwareAddAccounts", id, picks),
  /** Shows the account's address on its device; resolves once the user confirms it there. */
  hardwareShowAddress: (address: string) => call<void>("HardwareShowAddress", address),
  /** Reads a parallax: payment link pasted, scanned or opened. */
  payURIParse: (uri: string) => call<PayURI>("PayURIParse", uri),
  /** Makes a request for a payment to one of the wallet's accounts, as a link, and keeps it. */
  payRequestCreate: (req: PayURIRequest) => call<PayRequest>("PayRequestCreate", req),
  /** The requests the wallet made to an account ("" for all), newest first, each checked against the chain. */
  payRequests: (account: string) => call<PayRequest[]>("PayRequests", account),
  payRequestCancel: (id: string) => call<void>("PayRequestCancel", id),
  payRequestRemove: (id: string) => call<void>("PayRequestRemove", id),
  /** Marks a request paid by a transfer found for it. */
  payRequestConfirm: (id: string, tx: string) => call<void>("PayRequestConfirm", id, tx),
  /** The requests to the wallet's accounts, newest first. */
  payIncoming: () => call<IncomingRequest[]>("PayIncoming"),
  /** Puts an incoming request away without answering: the requester can't tell it from unseen. */
  payIncomingDismiss: (id: string, sender: string) => call<void>("PayIncomingDismiss", id, sender),
  /** Answers an incoming request no; the requester is told. */
  payIncomingDecline: (id: string, sender: string) => call<void>("PayIncomingDecline", id, sender),
  inboxStatus: (id: string) => call<InboxStatus>("InboxStatus", id),
  /** Accounts whose payment inbox waits for the user to turn it on (their key would show, or a device confirms). */
  inboxesPending: () => call<InboxStatus[]>("InboxesPending"),
  payAttention: () => call<PayAttention>("PayAttention"),
  /** Notes requests paid as seen (none given: all). */
  paySeen: (ids: string[] = []) => call<void>("PaySeen", ids),
  /** Opens an account's payment inbox: its key derived and statement signed (the session's password, or the device). */
  inboxOpen: (id: string) => call<InboxStatus>("InboxOpen", id),
  inboxClose: (id: string) => call<InboxStatus>("InboxClose", id),
  /** Drops what a requester asks an account from now on. */
  payMute: (account: string, requester: string) => call<void>("PayMute", account, requester),
  /** Sets a transfer found for a request aside as not its payment. */
  payRequestReject: (id: string, tx: string) => call<void>("PayRequestReject", id, tx),
  /** Installs the udev rules Linux needs, asking for an administrator's password. */
  hardwareSetupUSB: () => call<void>("HardwareSetupUSB"),
  offlineBuildRequest: (input: OfflineRequestInput) => call<SigningRequest>("OfflineBuildRequest", input),
  offlinePendingRequests: () => call<PendingRequest[]>("OfflinePendingRequests"),
  offlineDiscardRequest: (id: string) => call<void>("OfflineDiscardRequest", id),
  offlineReplaceRequest: (id: string) => call<SigningRequest>("OfflineReplaceRequest", id),
  offlineReviewSigned: (data: string) => call<SignedReview>("OfflineReviewSigned", data),
  offlineBroadcast: (data: string) => call<SentTx>("OfflineBroadcast", data),
  offlineReviewRequest: (data: string) => call<RequestReview>("OfflineReviewRequest", data),
  offlineSignRequest: (data: string) => call<SignedOffline>("OfflineSignRequest", data),
  messageSign: (address: string, message: string) => call<SignedMessage>("MessageSign", address, message),
  messageVerify: (address: string, message: string, signature: string) =>
    call<MessageCheck>("MessageVerify", address, message, signature),
  messageBuildRequest: (address: string, message: string) =>
    call<MessageRequest>("MessageBuildRequest", address, message),
  messageReviewRequest: (data: string) => call<MessageRequest>("MessageReviewRequest", data),
  messageSignRequest: (data: string) => call<SignedMessage>("MessageSignRequest", data),
  messageReviewSigned: (data: string) => call<SignedMessage & MessageCheck>("MessageReviewSigned", data),
  contacts: () => call<Contact[]>("Contacts"),
  contactAdd: (c: ContactInput) => call<Contact>("ContactAdd", c),
  contactUpdate: (id: string, c: ContactInput) => call<Contact>("ContactUpdate", id, c),
  contactSetFavorite: (id: string, on: boolean) => call<void>("ContactSetFavorite", id, on),
  contactRemove: (id: string) => call<void>("ContactRemove", id),
  contactsExport: (format: "json" | "csv") => call<string>("ContactsExport", format),
  contactsImport: (data: string) => call<ContactsImport>("ContactsImport", data),
  /** The development profile this copy runs as (make dev PROFILE=…), "" for the default one. */
  profile: () => call<string>("Profile"),
  /** block and index are where the history has it, so one older than the node's transaction index still reads; zero while waiting. */
  txDetails: (hash: string, block = 0, index = 0) => call<TxDetails>("TxDetails", hash, block, index),
  walletActivitySince: (after: number) =>
    call<{ transactions: WalletTx[]; head: number; pq: WalletPQEvent[] | null }>("WalletActivitySince", after),
  /** The gas price in wei a send goes out at with its fee left at Suggested: a quantum-safe account's policy price. */
  walletSuggestedPrice: (quantumSafe: boolean) => call<string>("WalletSuggestedPrice", quantumSafe),
  walletQuote: (from: string, to: string, valueWei: string, gasPriceWei: string) =>
    call<SendQuote>("WalletQuote", from, to, valueWei, gasPriceWei),
  walletSend: (req: SendRequest) => call<SentTx>("WalletSend", req),
  walletQuoteReplace: (from: string, hash: string, kind: ReplaceKind) =>
    call<ReplaceQuote>("WalletQuoteReplace", from, hash, kind),
  walletReplace: (req: ReplaceRequest) => call<SentTx>("WalletReplace", req),
  /** Holds the development chain's blocks back, or lets it seal again (make dev only). */
  devSetHold: (hold: boolean) => call<void>("DevSetHold", hold),
  /** Moves the node's data into the folder chosen, the node stopped meanwhile; where it went. */
  nodeMoveData: (chosen: string) => call<string>("NodeMoveData", chosen),
  nodeClearChainData: () => call<void>("NodeClearChainData"),

  getLogTail: (n: number) => call<LogLine[]>("GetLogTail", n),
  clearLogs: () => call<void>("ClearLogs"),
  setLogVerbosity: (n: number) => call<void>("SetLogVerbosity", n),

  version: () => call<string>("Version"),

  // Auto-update
  checkForUpdate: () => call<UpdateInfo | null>("CheckForUpdate"),
  /** The notes of every release up to the one running, newest first. */
  releaseNotes: () => call<ReleaseNotes[]>("ReleaseNotes"),
  getLatestUpdate: () => call<UpdateInfo | null>("GetLatestUpdate"),
  applyUpdate: () => call<void>("ApplyUpdate"),
  restartApp: () => call<void>("RestartApp"),
};
