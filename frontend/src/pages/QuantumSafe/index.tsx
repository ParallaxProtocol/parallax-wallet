import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { motion } from "motion/react";
import { Loader2, Plus, RotateCcw, ShieldCheck } from "lucide-react";
import { api, CONFIG_UPDATED_EVENT, walletError, type PQAccount, type PQDeposit } from "../../lib/api";
import { formatBalance, formatUnits, parseUnits } from "../../lib/format";
import { accountLabel, useWallet } from "../../lib/wallet";
import { useT } from "../../i18n";
import { CopyButton, Notice } from "../../components/ui/bits";
import { Panel } from "../../components/ui/Panel";
import { Pill } from "../../components/ui/Pill";
import { GlowCard } from "../../components/ui/GlowCard";
import { Segmented } from "../../components/ui/Segmented";
import { Select } from "../../components/ui/Select";
import Toggle from "../../components/ui/Toggle";
import { QRCode } from "../../components/ui/QRCode";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { PAGE_WIDE } from "../../lib/layout";
import { STAGGER, useStagger } from "../../lib/motion";
import { Address } from "../Wallet/common";
import { PQPayments, PQSend } from "./Send";
import { RelayServices } from "./Relays";
import { PQActivity } from "./Activity";
import { MoveProgress, useMove } from "./Move";

const LAX_DECIMALS = 18;
/** How often the page brings the accounts up to date: deposits swept, activations shown. */
const REFRESH_MS = 30_000;

type Sender = "wallet" | "exchange" | "pool";

/** The sender chosen last for an account, remembered on this computer only. */
function rememberedSender(id: string): Sender {
  try {
    const v = localStorage.getItem(`pq-sender:${id}`);
    if (v === "wallet" || v === "exchange" || v === "pool") return v;
  } catch {
    /* storage unavailable: the default */
  }
  return "exchange";
}

function rememberSender(id: string, s: Sender) {
  try {
    localStorage.setItem(`pq-sender:${id}`, s);
  } catch {
    /* not kept: chosen again next time */
  }
}

/**
 * QuantumSafePage lists the quantum-safe accounts and where each receives
 * (implementation plan §4.5). The page keeps them up to date with the
 * chain while it's open: deposits are swept, the first deposit activates
 * its account, and an account's own address appears once its activation
 * is final.
 */
export default function QuantumSafePage() {
  const t = useT();
  const stagger = useStagger();
  const move = useMove();
  const [accounts, setAccounts] = useState<PQAccount[] | null>(null);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      await api.pqRefresh().catch(() => {}); // the node may be syncing: the list still shows
      setAccounts(await api.pqAccounts());
      setError(null);
    } catch (e) {
      setError(walletError(e, t));
    }
  }, [t]);

  useEffect(() => {
    load();
    const timer = setInterval(load, REFRESH_MS);
    return () => clearInterval(timer);
  }, [load]);

  return (
    <div className={`flex flex-col gap-5 p-5 ${PAGE_WIDE}`}>
      <div className="flex items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="text-2xl font-semibold tracking-tight">{t("pq.title")}</h1>
          <p className="max-w-xl text-muted-foreground">{t("pq.explain")}</p>
        </div>
        <div className="flex shrink-0 flex-wrap gap-2">
          <Link to="/accounts/restore-quantum-safe" className="btn btn-secondary">
            <RotateCcw className="size-3.5" />
            {t("pq.restore.short")}
          </Link>
          <Link to="/accounts/new" className="btn btn-primary">
            <Plus className="size-3.5" />
            {t("pq.create.kind")}
          </Link>
        </div>
      </div>
      {error && <Notice tone="critical">{error}</Notice>}
      {move && move.stage !== "done" && (
        <div className="flex flex-col gap-2">
          <h2 className="text-lg font-semibold">{t("pq.move.title")}</h2>
          <MoveProgress move={move} />
        </div>
      )}
      {accounts === null && !error && <Loader2 className="size-4 animate-spin text-muted-foreground" />}
      {accounts?.length === 0 && <Notice tone="info">{t("pq.none")}</Notice>}
      <motion.div {...stagger} className="flex flex-col gap-5">
        {accounts?.map((a) => (
          <motion.div key={a.id} variants={STAGGER.item}>
            <AccountCard account={a} onChanged={load} />
          </motion.div>
        ))}
      </motion.div>
      <RelayServices />
      <p className="text-sm text-muted-foreground">{t("pq.upgradeOnlyInApp")}</p>
    </div>
  );
}

/** QuantumSafeBadge marks an account as quantum-safe. */
export function QuantumSafeBadge() {
  const t = useT();
  return (
    <Pill tone="good" title={t("pq.explain")}>
      <ShieldCheck className="size-3" />
      {t("pq.badge")}
    </Pill>
  );
}

function StatePill({ state }: { state: PQAccount["state"] }) {
  const t = useT();
  if (state === "deployed") return <QuantumSafeBadge />;
  if (state === "watch") return <Pill tone="warn">{t("pq.state.watch")}</Pill>;
  return <Pill tone={state === "deploying" ? "info" : "neutral"}>{t(`pq.state.${state}`)}</Pill>;
}

function AccountCard({ account: a, onChanged }: { account: PQAccount; onChanged: () => void }) {
  const t = useT();
  const [sender, setSender] = useState<Sender>(() => rememberedSender(a.id));
  const [mode, setMode] = useState<"receive" | "send" | "activity">("receive");
  const choose = (s: Sender) => {
    setSender(s);
    rememberSender(a.id, s);
  };
  return (
    <GlowCard>
      <div className="flex flex-col gap-5">
        <div className="flex flex-wrap items-center justify-between gap-3">
          <div className="flex min-w-0 items-center gap-3">
            {a.address && <AddressAvatar address={a.address} size={36} />}
            <div className="flex min-w-0 flex-col">
              <span className="truncate text-lg font-semibold">{a.name || t("pq.badge")}</span>
              {(a.state === "deployed" || a.state === "watch") && a.balanceWei !== "" && (
                <span className="text-muted-foreground tabular-nums">{formatBalance(a.balanceWei)} LAX</span>
              )}
            </div>
          </div>
          <StatePill state={a.state} />
        </div>
        {a.state === "watch" && (
          <>
            <Notice tone="warn">{t("pq.restore.watchNote")}</Notice>
            <PQActivity account={a} />
          </>
        )}
        {a.restore && <RestoreNotice account={a} onChanged={onChanged} />}
        {a.state === "deployed" && (
          <Segmented<"receive" | "send" | "activity">
            options={[
              { value: "receive", label: t("nav.receive") },
              { value: "send", label: t("nav.send") },
              { value: "activity", label: t("pq.activity.title") },
            ]}
            value={mode}
            onChange={setMode}
          />
        )}
        {a.state === "watch" ? null : mode === "activity" && a.state === "deployed" ? (
          <PQActivity account={a} />
        ) : mode === "send" && a.state === "deployed" ? (
          <PQSend account={a} onSent={onChanged} />
        ) : (
          <>
            <div className="flex flex-col gap-2">
              <span className="text-sm font-medium">{t("pq.receive.who")}</span>
              <Segmented<Sender>
                options={[
                  { value: "wallet", label: t("pq.receive.wallet") },
                  { value: "exchange", label: t("pq.receive.exchange") },
                  { value: "pool", label: t("pq.receive.pool") },
                ]}
                value={sender}
                onChange={choose}
                fill
              />
            </div>
            {sender === "wallet" ? (
              <FromWallet account={a} />
            ) : sender === "exchange" ? (
              <FromExchange account={a} onChanged={onChanged} />
            ) : (
              <FromPool account={a} onChanged={onChanged} />
            )}
          </>
        )}
        {a.state === "deployed" && <PQPayments account={a} />}
        {a.state === "deployed" && a.deposits.length > 0 && <BackgroundSetting account={a} onChanged={onChanged} />}
      </div>
    </GlowCard>
  );
}

/**
 * RestoreNotice is on a restored account until it can send: anything
 * another computer signed may still be waiting, so it's cancelled first,
 * and new payments wait until that cancel is final (PQ-ACCOUNT-SPEC.md
 * §6.3).
 */
function RestoreNotice({ account: a, onChanged }: { account: PQAccount; onChanged: () => void }) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  if (a.restore === "waiting") return <Notice tone="info">{t("pq.restore.waitingBody")}</Notice>;
  return (
    <Notice
      tone="warn"
      action={
        <button
          type="button"
          className="btn btn-tinted"
          disabled={busy}
          onClick={async () => {
            setBusy(true);
            setError(null);
            try {
              await api.pqCancelPending(a.id);
              onChanged();
            } catch (e) {
              setError(walletError(e, t));
            } finally {
              setBusy(false);
            }
          }}
        >
          {busy && <Loader2 className="size-3.5 animate-spin" />}
          {t("pq.restore.cancelCta")}
        </button>
      }
    >
      <span className="font-medium">{t("pq.restore.cancelTitle")}</span> {t("pq.restore.cancelBody")}
      {error && <span className="mt-1 block text-critical-ink">{error}</span>}
    </Notice>
  );
}

/**
 * BackgroundSetting moves an account's deposits into it while the wallet
 * is locked: their keys stay in protected memory while the app runs, and
 * are used for nothing but that (PQ-ACCOUNT-SPEC.md §10.4). It says what
 * that exposes, and for how long.
 */
function BackgroundSetting({ account: a, onChanged }: { account: PQAccount; onChanged: () => void }) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [running, setRunning] = useState(false);
  // Again as the account changes (a pool address turns it on) or the setting does
  useEffect(() => {
    const read = () => {
      api.getConfig().then(
        (c) => setRunning(!!c.keepRunning),
        () => {},
      );
    };
    read();
    window.addEventListener(CONFIG_UPDATED_EVENT, read);
    return () => window.removeEventListener(CONFIG_UPDATED_EVENT, read);
  }, [a]);
  const set = async (on: boolean) => {
    setBusy(true);
    setError(null);
    try {
      await api.pqSetBackground(a.id, on);
      onChanged();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="flex flex-col gap-1.5">
      <div className="flex items-center justify-between gap-4">
        <div className="flex min-w-0 flex-col">
          <span className="text-sm font-medium">{t("pq.background.title")}</span>
          <span className="text-sm text-muted-foreground">
            {a.background ? (running ? t("pq.background.on") : t("pq.background.onWhileOpen")) : t("pq.background.off")}
          </span>
        </div>
        <Toggle checked={a.background} onChange={set} disabled={busy} label={t("pq.background.title")} />
      </div>
      {error && <p className="text-sm text-critical-ink">{error}</p>}
    </div>
  );
}

/** ShownAddress is an address to receive at: a QR code, the address grouped in full, and a copy button. */
function ShownAddress({ address, caption }: { address: string; caption?: string }) {
  const t = useT();
  return (
    <div className="flex flex-col items-center gap-4 text-center">
      <div className="rounded-3xl bg-white p-3 ring-1 ring-black/5">
        <QRCode value={address} label={t("wallet.receive.qr")} />
      </div>
      {caption && <span className="text-sm text-muted-foreground">{caption}</span>}
      <Address value={address} className="max-w-md text-lg leading-relaxed" />
      <CopyButton value={address} label flat className="btn-lg min-w-48" />
    </div>
  );
}

function FromWallet({ account: a }: { account: PQAccount }) {
  const t = useT();
  if (a.state !== "deployed" || !a.address) {
    return <Notice tone="info">{t("pq.receive.walletBefore")}</Notice>;
  }
  return (
    <div className="flex flex-col gap-4">
      <ShownAddress address={a.address} />
      <Notice tone="info">{t("pq.receive.walletNote")}</Notice>
    </div>
  );
}

function FromExchange({ account: a, onChanged }: { account: PQAccount; onChanged: () => void }) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The newest one-time address that hasn't received yet: it's the one to give
  const open = [...a.deposits].reverse().find((d) => d.kind === "onetime" && !d.funded);
  const issue = async () => {
    setBusy(true);
    setError(null);
    try {
      await api.pqDepositAddress(a.id, "onetime", "");
      onChanged();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="flex flex-col gap-4">
      {open ? (
        <ShownAddress address={open.address} caption={t("pq.receive.oneTime")} />
      ) : (
        <p className="text-muted-foreground">{t("pq.receive.exchangeDesc")}</p>
      )}
      <div className="flex flex-wrap items-center gap-2">
        <button type="button" className="btn btn-secondary" disabled={busy} onClick={issue}>
          {busy && <Loader2 className="size-3.5 animate-spin" />}
          {open ? t("pq.receive.newAddress") : t("pq.receive.getAddress")}
        </button>
      </div>
      {error && <Notice tone="warn">{error}</Notice>}
      {a.state === "created" && <Activation account={a} onChanged={onChanged} />}
      {a.state === "deploying" && <Notice tone="info">{t("pq.receive.activating")}</Notice>}
      <Deposits deposits={a.deposits.filter((d) => d.kind === "onetime" && d.funded)} />
    </div>
  );
}

function FromPool({ account: a, onChanged }: { account: PQAccount; onChanged: () => void }) {
  const t = useT();
  const [name, setName] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const pools = a.deposits.filter((d) => d.kind === "pool");
  const add = async () => {
    if (!name.trim()) return;
    setBusy(true);
    setError(null);
    try {
      await api.pqDepositAddress(a.id, "pool", name.trim());
      setName("");
      onChanged();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="flex flex-col gap-4">
      <Notice tone="info">{t("pq.receive.poolNote")}</Notice>
      {pools.map((p) => (
        <Panel key={p.j} className="flex flex-col gap-3 p-4">
          <div className="flex items-center justify-between gap-3">
            <span className="font-medium">{p.name}</span>
            {p.balanceWei !== "" && p.balanceWei !== "0" && (
              <span className="text-sm text-muted-foreground tabular-nums">
                {t("pq.receive.waitingToMove", { amount: formatBalance(p.balanceWei) })}
              </span>
            )}
          </div>
          <Address value={p.address} className="text-sm" />
          <CopyButton value={p.address} label flat className="self-start" />
        </Panel>
      ))}
      <form
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          add();
        }}
      >
        <input
          className="input min-w-0 flex-1"
          value={name}
          onChange={(e) => setName(e.target.value)}
          placeholder={t("pq.receive.poolName")}
          aria-label={t("pq.receive.poolName")}
          maxLength={64}
        />
        <button type="submit" className="btn btn-secondary" disabled={busy || !name.trim()}>
          {busy && <Loader2 className="size-3.5 animate-spin" />}
          {t("pq.receive.addPool")}
        </button>
      </form>
      {error && <Notice tone="warn">{error}</Notice>}
      <p className="text-sm text-muted-foreground">{t("pq.receive.solo")}</p>
    </div>
  );
}

/** Deposits lists one-time addresses that have received, with what waits to move in. */
function Deposits({ deposits }: { deposits: PQDeposit[] }) {
  const t = useT();
  const waiting = deposits.filter((d) => d.balanceWei !== "" && d.balanceWei !== "0");
  if (waiting.length === 0) return null;
  return (
    <div className="flex flex-col gap-1 text-sm text-muted-foreground">
      {waiting.map((d) => (
        <span key={d.j} className="tabular-nums">
          {t("pq.receive.waitingToMove", { amount: formatBalance(d.balanceWei) })}
        </span>
      ))}
    </div>
  );
}

/**
 * Activation says what the first deposit needs to activate the account,
 * and offers to pay it from another of the wallet's accounts instead.
 */
function Activation({ account: a, onChanged }: { account: PQAccount; onChanged: () => void }) {
  const t = useT();
  const { info } = useWallet();
  const [need, setNeed] = useState<string | null>(null);
  const [paying, setPaying] = useState(false);
  const plain = (info?.accounts ?? []).filter((x) => !x.watchOnly);
  const [from, setFrom] = useState(plain[0]?.address ?? "");
  const [amount, setAmount] = useState("0.01");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    api
      .pqActivationNeeded(a.id)
      .then(setNeed)
      .catch(() => setNeed(null));
  }, [a.id]);

  const pay = async () => {
    const wei = parseUnits(amount, LAX_DECIMALS);
    if (wei === null || !from) return;
    setBusy(true);
    setError(null);
    try {
      await api.pqActivateFrom(a.id, from, wei.toString());
      setPaying(false);
      onChanged();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-3">
      <Notice tone="info">
        {t("pq.receive.firstDeposit", { amount: need ? formatUnits(need, LAX_DECIMALS) : "0.01" })}
      </Notice>
      {plain.length > 0 && !paying && (
        <button type="button" className="btn btn-flat self-start" onClick={() => setPaying(true)}>
          {t("pq.receive.payActivation")}
        </button>
      )}
      {paying && (
        <form
          className="flex flex-wrap items-center gap-2"
          onSubmit={(e) => {
            e.preventDefault();
            pay();
          }}
        >
          <Select
            value={from}
            options={plain.map((x) => ({ value: x.address, label: accountLabel(x, info?.accounts ?? [], t) }))}
            onChange={setFrom}
            aria-label={t("wallet.send.from")}
          />
          <input
            className="input w-32 tabular-nums"
            value={amount}
            onChange={(e) => setAmount(e.target.value)}
            inputMode="decimal"
            aria-label={t("pq.receive.activationAmount")}
          />
          <span className="text-muted-foreground">LAX</span>
          <button type="submit" className="btn btn-primary" disabled={busy}>
            {busy && <Loader2 className="size-3.5 animate-spin" />}
            {t("pq.receive.activate")}
          </button>
        </form>
      )}
      {error && <Notice tone="critical">{error}</Notice>}
    </div>
  );
}
