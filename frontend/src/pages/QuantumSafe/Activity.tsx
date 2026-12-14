import { useCallback, useEffect, useState } from "react";
import { AnimatePresence } from "motion/react";
import { ArrowDownLeft, ArrowUpRight, Ban, ChevronRight, HelpCircle, Loader2, Pickaxe, X } from "lucide-react";
import {
  api,
  walletError,
  type HistoryExecution,
  type HistoryPage,
  type HistoryTx,
  type PQAccount,
  type PQReconcile,
} from "../../lib/api";
import { formatInt, formatLax, formatUnits, sameAddress } from "../../lib/format";
import { confirmationsOf, FINAL_DEPTH } from "../../lib/finality";
import { useNode } from "../../lib/live";
import { useAgo, useT } from "../../i18n";
import { Notice } from "../../components/ui/bits";
import { Panel } from "../../components/ui/Panel";
import { Pill } from "../../components/ui/Pill";
import { IconBadge } from "../../components/ui/IconBadge";
import { Tooltip } from "../../components/ui/Tooltip";
import { TechnicalDetails } from "../../components/ui/TechnicalDetails";
import { Unfold } from "../Overview/parts";
import { Counterparty, tokenText } from "../Wallet/Activity";

const lax = (wei: string | bigint) => formatUnits(wei, 18);

/** A row of a quantum-safe account's activity: one thing its events say happened. */
type Row = {
  key: string;
  tx: HistoryTx;
  kind: "sent" | "received" | "activated" | "cancelled" | "mined" | "token";
  failed: boolean;
  /** LAX moved, the fee reserve's top-up left out; a token's text for a token row. */
  amountWei: string;
  token?: string;
  other: string;
  others: number;
  execution?: HistoryExecution;
};

/** rowsOf is what one history item shows: each intent the account ran, each payment it received, a mined block, or a token. */
function rowsOf(tx: HistoryTx, account: string): Row[] {
  const base = { tx, failed: false, amountWei: "0", other: "", others: 0 };
  if (tx.kind === "mined") return [{ ...base, key: `mined:${tx.blockHash}`, kind: "mined", amountWei: tx.valueWei }];
  const out: Row[] = [];
  tx.pq?.executions?.forEach((e, i) => {
    const payments = e.calls.filter((c) => c.role !== "feeReserve");
    const total = payments.reduce((s, c) => s + BigInt(c.valueWei), 0n);
    out.push({
      ...base,
      key: `${tx.hash}:x${i}`,
      kind: e.cancel ? "cancelled" : "sent",
      failed: !e.success,
      amountWei: total.toString(),
      other: payments[0]?.to ?? "",
      others: Math.max(0, payments.length - 1),
      execution: e,
    });
  });
  tx.pq?.received?.forEach((r, i) => {
    out.push({
      ...base,
      key: `${tx.hash}:r${i}`,
      kind: r.viaFactory ? "activated" : "received",
      amountWei: r.valueWei,
      other: r.from,
    });
  });
  if (out.length === 0 && tx.tokens?.length) {
    const tk = tx.tokens[0];
    const incoming = sameAddress(tk.to, account);
    out.push({
      ...base,
      key: `${tx.hash}:t`,
      kind: "token",
      token: `${incoming ? "+" : "−"}${tokenText(tk)}`,
      other: incoming ? tk.from : tk.to,
    });
  }
  return out;
}

/**
 * PQActivity is a quantum-safe account's history, as its own events say
 * it (PQ-ACCOUNT-SPEC.md §10.2): payments it sent, with what each cost and
 * any fee-reserve top-up, and whether its batch ran; LAX it received, its
 * activation by the account that paid it; and LAX that came with no event
 * to show it, as "other incoming", from its balance.
 */
export function PQActivity({ account }: { account: PQAccount }) {
  const t = useT();
  const node = useNode();
  const head = node?.currentBlock ?? 0;
  const [page, setPage] = useState<HistoryPage | null>(null);
  const [older, setOlder] = useState<HistoryTx[]>([]);
  const [next, setNext] = useState("");
  const [loadingMore, setLoadingMore] = useState(false);
  const [recon, setRecon] = useState<PQReconcile | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [opened, setOpened] = useState<string | null>(null);

  // The newest page again with each block; pages read further down stay
  const load = useCallback(async () => {
    try {
      const p = await api.pqHistory(account.id, {});
      setPage(p);
      setNext((n) => (older.length === 0 ? p.next : n));
      setError(null);
      setRecon(await api.pqReconcile(account.id));
    } catch (e) {
      setError(walletError(e, t));
    }
  }, [account.id, older.length, t]);

  useEffect(() => {
    load();
  }, [load, head]);

  const more = async () => {
    if (!next) return;
    setLoadingMore(true);
    try {
      const p = await api.pqHistory(account.id, { cursor: next });
      setOlder((o) => [...o, ...p.transactions]);
      setNext(p.next);
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setLoadingMore(false);
    }
  };

  if (!page && !error) return <Loader2 className="size-4 animate-spin text-muted-foreground" />;
  const seen = new Set<string>();
  const rows = [...(page?.transactions ?? []), ...older]
    .flatMap((tx) => rowsOf(tx, account.address))
    .filter((r) => (seen.has(r.key) ? false : (seen.add(r.key), true)));
  const other = recon?.complete && BigInt(recon.otherWei) > 0n ? recon.otherWei : "";

  return (
    <div className="flex flex-col gap-2">
      <span className="text-sm font-medium">{t("pq.activity.title")}</span>
      {error && <Notice tone="critical">{error}</Notice>}
      {page && !page.complete && <Notice tone="info">{t("pq.activity.indexing")}</Notice>}
      {rows.length === 0 && !other ? (
        <p className="text-sm text-muted-foreground">{t("pq.activity.none")}</p>
      ) : (
        <Panel className="flex flex-col divide-y divide-border">
          {other && (
            <div className="flex items-center gap-3 px-4 py-3">
              <IconBadge icon={HelpCircle} tone="good" />
              <div className="flex min-w-0 flex-1 items-center gap-1.5 font-medium">
                {t("pq.activity.other")}
                <Tooltip content={t("pq.activity.otherTip")}>
                  <HelpCircle className="size-3.5 text-muted-foreground" aria-label={t("pq.activity.otherTip")} />
                </Tooltip>
              </div>
              <span className="font-semibold text-good-ink tabular-nums">+{formatLax(other, 6)} LAX</span>
            </div>
          )}
          {rows.map((r) => (
            <ActivityRow
              key={r.key}
              r={r}
              head={head}
              opened={opened === r.key}
              onToggle={() => setOpened(opened === r.key ? null : r.key)}
            />
          ))}
        </Panel>
      )}
      {next && (
        <button type="button" className="btn btn-flat self-start" disabled={loadingMore} onClick={more}>
          {loadingMore && <Loader2 className="size-3.5 animate-spin" />}
          {t("pq.activity.more")}
        </button>
      )}
    </div>
  );
}

function ActivityRow({ r, head, opened, onToggle }: { r: Row; head: number; opened: boolean; onToggle: () => void }) {
  const t = useT();
  const ago = useAgo();
  const incoming = r.kind === "received" || r.kind === "activated" || r.kind === "mined";
  const conf = confirmationsOf(r.tx.block, head);
  const e = r.execution;
  const topUp = e?.calls.filter((c) => c.role === "feeReserve").reduce((s, c) => s + BigInt(c.valueWei), 0n) ?? 0n;
  const refused = e?.success && e.calls.some((c) => c.refused);
  const label = {
    sent: t("wallet.kind.out"),
    received: t("wallet.kind.in"),
    activated: t("pq.activity.activated"),
    cancelled: t("pq.payments.cancelled"),
    mined: t("wallet.kind.mined"),
    token: incoming ? t("wallet.kind.in") : t("wallet.kind.out"),
  }[r.kind];
  const icon = r.failed
    ? X
    : r.kind === "cancelled"
      ? Ban
      : r.kind === "mined"
        ? Pickaxe
        : incoming
          ? ArrowDownLeft
          : ArrowUpRight;
  return (
    <div className="flex flex-col">
      <button
        type="button"
        onClick={onToggle}
        aria-expanded={opened}
        className="flex items-center gap-3 px-4 py-3 text-left transition-colors hover:bg-hover"
      >
        <IconBadge icon={icon} tone={r.failed ? "critical" : incoming ? "good" : "neutral"} />
        <div className="flex min-w-0 flex-1 flex-col">
          <div className="flex flex-wrap items-center gap-2 font-medium">
            {label}
            {r.failed && <Pill tone="critical">{t("pq.payments.failed")}</Pill>}
            {refused && <Pill tone="warn">{t("pq.activity.refused")}</Pill>}
            {!r.failed && r.kind !== "mined" && conf < FINAL_DEPTH && (
              <Pill tone="info" className="tabular-nums">
                {t("wallet.tx.finalizing", { n: formatInt(conf), total: formatInt(FINAL_DEPTH) })}
              </Pill>
            )}
          </div>
          <div className="truncate text-sm text-muted-foreground tabular-nums">
            {t("wallet.inBlock", { block: formatInt(r.tx.block) })}
            {r.kind === "mined" && (r.tx.maturesAt ?? 0) > head && (
              <>
                {" · "}
                {t("wallet.mined.maturesAt", { block: formatInt(r.tx.maturesAt ?? 0) })}
              </>
            )}
            {r.other && (
              <>
                {" · "}
                {incoming || (r.kind === "token" && r.token?.startsWith("+"))
                  ? t("wallet.row.from")
                  : t("wallet.row.to")}{" "}
                <Counterparty address={r.other} />
                {r.others > 0 && ` ${t("pq.activity.andMore", { n: formatInt(r.others) })}`}
              </>
            )}
          </div>
        </div>
        <div className="text-right tabular-nums">
          <div
            className={`font-semibold ${r.failed || r.kind === "cancelled" ? "text-muted-foreground line-through" : incoming ? "text-good-ink" : ""}`}
          >
            {r.token ?? (
              <>
                {r.failed || r.kind === "cancelled" ? "" : incoming ? "+" : "−"}
                {formatLax(r.amountWei, 6)} <span className="font-normal text-muted-foreground">LAX</span>
              </>
            )}
          </div>
          <div className="text-sm text-muted-foreground">{ago(r.tx.timestamp)}</div>
        </div>
        <ChevronRight
          className={`size-4 shrink-0 text-muted-foreground transition-transform duration-200 ${opened ? "rotate-90" : ""}`}
        />
      </button>
      <AnimatePresence initial={false}>
        {opened && (
          <Unfold>
            <div className="flex flex-col gap-2 px-4 pb-3 text-sm">
              {e && (
                <>
                  <span className="tabular-nums">
                    {t("pq.activity.fee", { amount: lax(e.feePaid ? e.feeWei : "0") })}
                  </span>
                  {topUp > 0n && (
                    <span className="text-muted-foreground tabular-nums">
                      {t("pq.activity.feeReserve", { amount: lax(topUp) })}
                    </span>
                  )}
                  {e.calls.length > 1 &&
                    e.calls
                      .filter((c) => c.role !== "feeReserve")
                      .map((c, i) => (
                        <span key={i} className="flex items-center gap-2 tabular-nums">
                          {lax(c.valueWei)} LAX {t("wallet.row.to")} <Counterparty address={c.to} />
                          {c.refused && <Pill tone="warn">{t("pq.activity.refused")}</Pill>}
                        </span>
                      ))}
                  {!e.known && <span className="text-muted-foreground">{t("pq.activity.unknown")}</span>}
                  {!e.success && e.failure && (
                    <span className="text-muted-foreground">{t("pq.activity.failure", { reason: e.failure })}</span>
                  )}
                </>
              )}
              {r.tx.hash && (
                <TechnicalDetails>
                  <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-muted-foreground">
                    <dt>{t("pq.activity.tx")}</dt>
                    <dd className="truncate font-mono">{r.tx.hash}</dd>
                    <dt>{t("wallet.tx.block")}</dt>
                    <dd className="tabular-nums">{formatInt(r.tx.block)}</dd>
                    {e && (
                      <>
                        <dt>{t("pq.activity.submitter")}</dt>
                        <dd className="truncate font-mono">{e.submitter}</dd>
                      </>
                    )}
                  </dl>
                </TechnicalDetails>
              )}
            </div>
          </Unfold>
        )}
      </AnimatePresence>
    </div>
  );
}
