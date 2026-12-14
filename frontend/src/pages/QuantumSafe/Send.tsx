import { useCallback, useEffect, useState } from "react";
import { Loader2, OctagonAlert, RotateCcw, Rocket, X } from "lucide-react";
import { api, walletError, type PQAccount, type PQIntent, type PQQueued, type PQQuote } from "../../lib/api";
import { formatInt, formatUnits, parseUnits } from "../../lib/format";
import { FINAL_DEPTH } from "../../lib/finality";
import { useNode } from "../../lib/live";
import { useT } from "../../i18n";
import { Notice } from "../../components/ui/bits";
import { Panel } from "../../components/ui/Panel";
import { Pill } from "../../components/ui/Pill";
import { Tooltip } from "../../components/ui/Tooltip";
import { Address, Checkbox } from "../Wallet/common";

const LAX_DECIMALS = 18;
const lax = (wei: string | bigint) => formatUnits(wei, LAX_DECIMALS);

/**
 * PQSend pays from a quantum-safe account (implementation plan §4.6): the
 * fee as an upper bound with what it usually is, any fee-reserve top-up,
 * Max keeping the fee aside, and, while a payment waits for its block,
 * the queue it joins instead.
 */
export function PQSend({ account, onSent }: { account: PQAccount; onSent: () => void }) {
  const t = useT();
  const [to, setTo] = useState("");
  const [amount, setAmount] = useState("");
  const [quote, setQuote] = useState<PQQuote | null>(null);
  const [quoteError, setQuoteError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<"sent" | "queued" | null>(null);
  // Exchanges often don't credit LAX from a contract: through an outbox (§8.10)
  const [toExchange, setToExchange] = useState(false);

  const wei = amount ? parseUnits(amount, LAX_DECIMALS) : null;
  const ready = /^0x[0-9a-fA-F]{40}$/.test(to.trim()) && wei !== null && wei > 0n;

  useEffect(() => {
    setQuote(null);
    setQuoteError(null);
    if (!ready || wei === null) return;
    let alive = true;
    const timer = setTimeout(() => {
      api
        .pqQuote(account.id, to.trim(), wei.toString(), toExchange)
        .then((q) => alive && setQuote(q))
        .catch((e) => alive && setQuoteError(walletError(e, t)));
    }, 300);
    return () => {
      alive = false;
      clearTimeout(timer);
    };
  }, [account.id, to, amount, ready, toExchange, t]); // eslint-disable-line react-hooks/exhaustive-deps

  const send = async () => {
    if (!ready || wei === null || busy) return;
    setBusy(true);
    setError(null);
    try {
      const res = await api.pqSend(account.id, to.trim(), wei.toString(), toExchange);
      setDone(res.queued ? "queued" : "sent");
      setTo("");
      setAmount("");
      onSent();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const max = async () => {
    if (!/^0x[0-9a-fA-F]{40}$/.test(to.trim())) return;
    try {
      const q = await api.pqQuote(account.id, to.trim(), "1", toExchange);
      setAmount(lax(q.maxValueWei));
    } catch (e) {
      setQuoteError(walletError(e, t));
    }
  };

  if (done) {
    return (
      <div className="flex flex-col gap-3">
        <Notice tone="info">{done === "sent" ? t("pq.send.sent") : t("pq.send.queuedDone")}</Notice>
        <button type="button" className="btn btn-secondary self-start" onClick={() => setDone(null)}>
          {t("pq.send.another")}
        </button>
      </div>
    );
  }

  return (
    <form
      className="flex flex-col gap-3"
      onSubmit={(e) => {
        e.preventDefault();
        send();
      }}
    >
      <input
        className="input font-mono"
        value={to}
        onChange={(e) => setTo(e.target.value)}
        placeholder="0x…"
        aria-label={t("pq.send.to")}
        spellCheck={false}
      />
      <div className="flex items-center gap-2">
        <input
          className="input min-w-0 flex-1 tabular-nums"
          value={amount}
          onChange={(e) => setAmount(e.target.value)}
          inputMode="decimal"
          placeholder="0.0"
          aria-label={t("pq.send.amount")}
        />
        <span className="text-muted-foreground">LAX</span>
        <Tooltip content={t("pq.send.maxTip")}>
          <button type="button" className="btn btn-flat" onClick={max}>
            {t("pq.send.max")}
          </button>
        </Tooltip>
      </div>
      {quote?.exchange ? (
        <Notice tone="info">{t("pq.send.knownExchange", { name: quote.exchange })}</Notice>
      ) : (
        <Checkbox checked={toExchange} onChange={setToExchange}>
          <span className="flex flex-col">
            <span>{t("pq.send.toExchange")}</span>
            <span className="text-sm text-muted-foreground">{t("pq.send.toExchangeDesc")}</span>
          </span>
        </Checkbox>
      )}
      {quote && (
        <div className="flex flex-col gap-1 text-sm text-muted-foreground">
          <span>{t("pq.send.fee", { max: lax(quote.maxFeeWei), typical: lax(quote.typicalFeeWei) })}</span>
          {quote.topUpWei && <span>{t("pq.send.topUp", { amount: lax(quote.topUpWei) })}</span>}
          {quote.forwardFeeWei && <span>{t("pq.send.outboxFee", { amount: lax(quote.forwardFeeWei) })}</span>}
          <span>{t("pq.send.timing")}</span>
        </div>
      )}
      {quote && !quote.sufficient && <Notice tone="warn">{t("pq.send.needFees")}</Notice>}
      {quote?.blocked && <Notice tone="info">{t("pq.send.blocked")}</Notice>}
      {quote?.queued && !quote.blocked && <Notice tone="info">{t("pq.send.willQueue")}</Notice>}
      {quoteError && <Notice tone="warn">{quoteError}</Notice>}
      {error && <Notice tone="critical">{error}</Notice>}
      <button
        type="submit"
        className="btn btn-primary self-start"
        disabled={!ready || busy || !quote || !quote.sufficient}
      >
        {busy && <Loader2 className="size-3.5 animate-spin" />}
        {busy ? t("pq.send.signing") : quote?.queued || quote?.blocked ? t("pq.send.addToQueue") : t("pq.send.cta")}
      </button>
    </form>
  );
}

/**
 * PQPayments lists an account's payments with how far each is from final,
 * and its queue. A waiting payment can be sped up within what it was
 * signed for, or a cancel tried, "Keep waiting" the default.
 */
export function PQPayments({ account }: { account: PQAccount }) {
  const t = useT();
  const node = useNode();
  const head = node?.currentBlock ?? 0;
  const [intents, setIntents] = useState<PQIntent[]>([]);
  const [queue, setQueue] = useState<PQQueued[]>([]);
  const [error, setError] = useState<string | null>(null);

  const load = useCallback(async () => {
    try {
      const r = await api.pqIntents(account.id);
      setIntents(r.intents);
      setQueue(r.queue);
    } catch (e) {
      setError(walletError(e, t));
    }
  }, [account.id, t]);

  // Again with each block, the pills counting it, and as the page reads
  // the account again, after each send or change
  useEffect(() => {
    load();
  }, [load, head, account]);

  if (intents.length === 0 && queue.length === 0) return null;
  return (
    <div className="flex flex-col gap-2">
      <span className="text-sm font-medium">{t("pq.payments.title")}</span>
      {error && <Notice tone="critical">{error}</Notice>}
      <Panel className="flex flex-col divide-y divide-border">
        {queue.map((q) => (
          <div key={q.id} className="flex items-center gap-3 px-4 py-3">
            <div className="flex min-w-0 flex-1 flex-col">
              <span className="tabular-nums">{t("pq.payments.amountTo", { amount: lax(q.valueWei) })}</span>
              <Address value={q.to} className="truncate text-sm text-muted-foreground" />
            </div>
            <Pill tone="neutral">{t("pq.payments.queued")}</Pill>
            <button
              type="button"
              className="btn btn-flat"
              onClick={async () => {
                try {
                  await api.pqUnqueue(account.id, q.id);
                  load();
                } catch (e) {
                  setError(walletError(e, t));
                }
              }}
            >
              <X className="size-3.5" />
              {t("pq.payments.unqueue")}
            </button>
          </div>
        ))}
        {intents.map((p) => (
          <Payment key={p.nonce} account={account} p={p} onChanged={load} />
        ))}
      </Panel>
    </div>
  );
}

function Payment({ account, p, onChanged }: { account: PQAccount; p: PQIntent; onChanged: () => void }) {
  const t = useT();
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const total = p.calls.reduce((s, c) => s + BigInt(c.valueWei), 0n);
  const act = async (fn: () => Promise<unknown>) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
      setConfirming(false);
      onChanged();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };
  const failed = (p.state === "mined" || p.state === "final") && !p.success && !p.cancel;
  return (
    <div className="flex flex-col gap-2 px-4 py-3">
      <div className="flex items-center gap-3">
        <div className="flex min-w-0 flex-1 flex-col">
          <span className={`tabular-nums ${failed || p.cancel || p.state === "expired" ? "line-through" : ""}`}>
            {p.calls.length > 1
              ? t("pq.payments.together", { amount: lax(total), n: formatInt(p.calls.length) })
              : t("pq.payments.amountTo", { amount: lax(total) })}
          </span>
          {p.calls.length === 1 && <Address value={p.calls[0].to} className="truncate text-sm text-muted-foreground" />}
          {p.calls.some((c) => c.exchange) && (
            <span className="text-sm text-muted-foreground">
              {p.calls.every((c) => !c.exchange || c.forwarded) ? t("pq.send.exchangePaid") : t("pq.send.viaOutbox")}
            </span>
          )}
        </div>
        <StatusPill p={p} failed={failed} />
      </div>
      {p.reorged && p.state === "pending" && <Notice tone="warn">{t("pq.payments.reorged")}</Notice>}
      {p.state === "pending" && !p.cancelling && !confirming && (
        <div className="flex flex-wrap gap-2">
          <Tooltip content={t("pq.payments.speedUpTip", { amount: lax(p.maxFeeWei ?? "0") })}>
            <button
              type="button"
              className="btn btn-flat"
              disabled={busy || !p.canSpeedUp}
              onClick={() => act(() => api.pqSpeedUp(account.id, p.nonce))}
            >
              <Rocket className="size-3.5" />
              {t("pq.payments.speedUp")}
            </button>
          </Tooltip>
          <button type="button" className="btn btn-flat" disabled={busy} onClick={() => setConfirming(true)}>
            <RotateCcw className="size-3.5" />
            {t("pq.payments.cancel")}
          </button>
        </div>
      )}
      {confirming && (
        <div
          role="alertdialog"
          aria-label={t("pq.payments.cancelTitle")}
          className="flex flex-col gap-2 rounded-lg bg-muted/60 p-3"
        >
          <span className="font-medium">{t("pq.payments.cancelTitle")}</span>
          <span className="text-sm text-muted-foreground">{t("pq.payments.cancelBody")}</span>
          <div className="flex gap-2">
            <button type="button" className="btn btn-primary" autoFocus onClick={() => setConfirming(false)}>
              {t("pq.payments.keepWaiting")}
            </button>
            <button
              type="button"
              className="btn btn-secondary"
              disabled={busy}
              onClick={() => act(() => api.pqCancel(account.id, p.nonce))}
            >
              {busy && <Loader2 className="size-3.5 animate-spin" />}
              {t("pq.payments.tryCancel")}
            </button>
          </div>
        </div>
      )}
      {error && (
        <p className="flex items-center gap-1.5 text-sm text-critical-ink">
          <OctagonAlert className="size-3.5" />
          {error}
        </p>
      )}
    </div>
  );
}

function StatusPill({ p, failed }: { p: PQIntent; failed: boolean }) {
  const t = useT();
  if (p.state === "expired") return <Pill tone="neutral">{t("pq.payments.expired")}</Pill>;
  if (p.state === "pending") {
    return <Pill tone="info">{p.cancelling ? t("pq.payments.cancelling") : t("pq.payments.waiting")}</Pill>;
  }
  if (p.cancel) return <Pill tone="neutral">{t("pq.payments.cancelled")}</Pill>;
  if (failed) return <Pill tone="critical">{t("pq.payments.failed")}</Pill>;
  if (p.state === "final" || p.confirmations >= FINAL_DEPTH) return <Pill tone="good">{t("wallet.tx.final")}</Pill>;
  return (
    <Tooltip content={t("wallet.tx.finalizingTip")}>
      <Pill tone="info" className="tabular-nums">
        {t("wallet.tx.finalizing", { n: formatInt(p.confirmations), total: formatInt(FINAL_DEPTH) })}
      </Pill>
    </Tooltip>
  );
}
