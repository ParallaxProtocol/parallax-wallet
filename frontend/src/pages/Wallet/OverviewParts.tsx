import { useEffect, useId, useState, type ReactNode } from "react";
import { useNavigate } from "react-router-dom";
import { ArrowDown, ArrowUp, HandCoins, LoaderCircle } from "lucide-react";
import { api, onEvent, type AddressView, type IncomingRequest, type WalletAccount } from "../../lib/api";
import { formatLax, formatUnits, shortHex } from "../../lib/format";
import { useNode } from "../../lib/live";
import { useNow } from "../../lib/useNow";
import { motion } from "motion/react";
import { useContacts } from "../../lib/contacts";
import { confirmationsOf, useFinalDepth } from "../../lib/finality";
import { useAgo, useT, useTn } from "../../i18n";
import { CardRow } from "../../components/ui/CardRow";
import { SummaryCard } from "../../components/ui/SummaryCard";
import { TILE } from "../../components/ui/IconTile";
import { useHistoryStats } from "./Activity";
import { BalanceFigure } from "./AccountCard";

/*
 * The Overview's parts besides the account's card, shared by a standard
 * account's and a quantum-safe one's.
 */

/**
 * OverviewCards are the Overview's glance at the account's month, as the
 * Payments page's cards: what it received and what it sent since the
 * month began (how many, and the LAX), and what's on its way (in the pool,
 * or in a block not yet final, the least confirmed's progress under it).
 * Each opens its part of the History. Nothing while the node is off: the
 * card's banner says so.
 */
export function OverviewCards({ account, view }: { account: WalletAccount; view: AddressView | null }) {
  const t = useT();
  const tn = useTn();
  const navigate = useNavigate();
  const node = useNode();
  const depth = useFinalDepth();
  const now = useNow(60_000);
  const running = !!node?.running;
  const month = new Date(now);
  const since = Math.floor(new Date(month.getFullYear(), month.getMonth(), 1).getTime() / 1000);
  const stats = useHistoryStats(account.address, running, since);
  if (!running) return null;

  const head = view?.headBlock ?? 0;
  const pending = view?.pending.length ?? 0;
  const confirming = (view?.transactions ?? []).filter(
    (tx) => tx.kind !== "mined" && tx.block > 0 && confirmationsOf(tx.block, head) < depth,
  );
  const least = confirming.reduce((n, tx) => Math.min(n, confirmationsOf(tx.block, head)), depth);
  const counted = !!stats?.complete;
  const w = stats?.since;
  return (
    <div className="grid grid-cols-1 gap-3 sm:grid-cols-3">
      <SummaryCard
        onClick={() => navigate("/history?filter=in")}
        color={TILE.green}
        icon={ArrowDown}
        count={w?.in ?? 0}
        counting={!counted}
        figure={w ? `+${formatLax(w.inWei, 2)}` : undefined}
        label={t("wallet.month.in")}
        line={counted && w ? tn("wallet.month.payments", w.in) : "…"}
      />
      <SummaryCard
        onClick={() => navigate("/history?filter=out")}
        color={TILE.blue}
        icon={ArrowUp}
        count={w?.out ?? 0}
        counting={!counted}
        figure={w ? `−${formatLax(w.outWei, 2)}` : undefined}
        label={t("wallet.month.out")}
        line={counted && w ? tn("wallet.month.payments", w.out) : "…"}
      />
      <SummaryCard
        onClick={() => navigate("/history")}
        color={TILE.indigo}
        icon={LoaderCircle}
        count={pending + confirming.length}
        counting={!view}
        moving={pending + confirming.length > 0}
        label={t("wallet.month.moving")}
        line={
          confirming.length > 0
            ? t("wallet.month.confirming", { n: least, depth })
            : pending > 0
              ? t("wallet.month.waiting")
              : t("wallet.month.none")
        }
      />
    </div>
  );
}

/**
 * PayRequestsBanner says what payment requests wait on the wallet, any of
 * its accounts': one by who asks and for how much, several by how many and
 * what they come to; Review opens the Payments page. Nothing while none
 * waits.
 */
export function PayRequestsBanner() {
  const t = useT();
  const ago = useAgo();
  const navigate = useNavigate();
  const now = useNow(15_000);
  const { byAddress } = useContacts();
  const [list, setList] = useState<IncomingRequest[]>([]);
  const [tick, setTick] = useState(0);
  useEffect(() => onEvent("payrequests", () => setTick((n) => n + 1)), []);
  useEffect(() => {
    let alive = true;
    api.payIncoming().then(
      (l) => alive && setList(l ?? []),
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [tick]);

  const open = list.filter((r) => r.state === "new" && r.exp * 1000 > now);
  if (open.length === 0) return null;
  const review = (
    <button type="button" className="btn btn-tinted shrink-0" onClick={() => navigate("/payments")}>
      {t("payreq.banner.review")}
    </button>
  );
  if (open.length === 1) {
    const r = open[0];
    // A contact by name, anyone else by the address: never a name the memo gives (§7.4)
    const name = byAddress(r.to)?.name ?? shortHex(r.to, 6, 4);
    return (
      <CardRow
        tone="info"
        icon={HandCoins}
        title={t("payreq.banner.one", { name, amount: formatLax(r.amountWei, 6) })}
        desc={[r.memo, t("payreq.expires", { when: ago(r.exp, now) })].filter(Boolean).join(" · ")}
        action={review}
      />
    );
  }
  const total = open.reduce((n, r) => n + BigInt(r.amountWei), 0n);
  return (
    <CardRow
      tone="info"
      icon={HandCoins}
      title={t("payreq.banner.many", { n: open.length })}
      desc={t("payreq.banner.manyDesc", { amount: formatLax(total.toString(), 6) })}
      action={review}
    />
  );
}

/**
 * TrendedBalance is the card's balance with its chart beside it, where the
 * card has room, and how much it changed over the chart's days leading
 * the line under it, as the BalanceFigure's status says where it was read.
 */
export function TrendedBalance({
  address,
  balanceWei,
  head,
  status,
  note,
}: {
  address: string;
  balanceWei: string | undefined;
  head: number;
  status: ReactNode;
  note?: ReactNode;
}) {
  const t = useT();
  const trend = useBalanceTrend(address, balanceWei, head);
  const delta = trend?.delta ?? 0n;
  const amount = formatLax((delta < 0n ? -delta : delta).toString(), 2);
  return (
    <div className="@container flex items-end justify-between gap-6">
      <BalanceFigure
        balanceWei={balanceWei}
        note={note}
        status={
          <>
            {delta !== 0n && (
              <>
                <span className={delta > 0n ? "text-good-ink" : "text-critical-ink"}>
                  {delta > 0n ? "▲" : "▼"} {t("wallet.month.delta", { amount: `${delta > 0n ? "+" : "−"}${amount}` })}
                </span>
                {" · "}
              </>
            )}
            {status}
          </>
        }
      />
      {trend && <BalanceChart trend={trend} className="mb-6 hidden shrink-0 @2xl:block" />}
    </div>
  );
}

/** How far back the balance's chart goes. */
const TREND_DAYS = 30;

/**
 * useBalanceTrend is the account's balance over the last TREND_DAYS days,
 * walked back from what it holds now by what each item changed it by
 * (walletHistoryStats' moves: what it received, less what it sent and paid
 * in fees; a reward from when it can be spent), and how much it changed
 * over them. Null until the history is counted, or with the balance
 * unknown.
 */
export function useBalanceTrend(address: string, balanceWei: string | undefined, head: number) {
  const node = useNode();
  const now = useNow(60_000);
  const since = Math.floor(now / 1000) - TREND_DAYS * 86_400;
  const stats = useHistoryStats(address, !!node?.running, since);
  if (!stats?.complete || !balanceWei) return null;
  const toLax = (wei: bigint) => Number(formatUnits(wei.toString(), 18));
  // Newest first: each item's value after it, then before it, a step at its time
  let cur = BigInt(balanceWei);
  const points: { t: number; v: number }[] = [{ t: now / 1000, v: toLax(cur) }];
  for (const m of stats.moves) {
    if (m.maturesAt && m.maturesAt > head) continue; // not in the balance yet
    points.push({ t: m.time, v: toLax(cur) });
    cur -= BigInt(m.netWei);
    points.push({ t: m.time, v: toLax(cur) });
  }
  points.push({ t: since, v: toLax(cur) });
  points.reverse();
  return { points, from: since, to: now / 1000, delta: BigInt(balanceWei) - cur };
}

/**
 * BalanceChart is the balance's line over the trend's days, as a stock's in
 * Stocks: green where it rose over them, red where it fell, the brand's
 * colour where it held; drawn in from the left as it first shows, a wash
 * under it.
 */
export function BalanceChart({
  trend,
  className = "",
}: {
  trend: NonNullable<ReturnType<typeof useBalanceTrend>>;
  className?: string;
}) {
  // An id a url() can name: useId's own holds colons
  const id = `trend${useId().replace(/[^a-zA-Z0-9_-]/g, "")}`;
  const W = 220;
  const H = 64;
  const pad = 4;
  const { points, from, to, delta } = trend;
  const values = points.map((p) => p.v);
  const lo = Math.min(...values);
  const hi = Math.max(...values);
  const x = (t: number) => ((t - from) / Math.max(1, to - from)) * W;
  // Level, it runs along the middle
  const y = (v: number) => (hi === lo ? H / 2 : pad + (1 - (v - lo) / (hi - lo)) * (H - 2 * pad));
  const line = points.map((p, i) => `${i ? "L" : "M"}${x(p.t).toFixed(1)} ${y(p.v).toFixed(1)}`).join(" ");
  const color = delta > 0n ? "#30b158" : delta < 0n ? "#ff453a" : "var(--app-brand)";
  return (
    <svg viewBox={`0 0 ${W} ${H}`} className={`h-16 w-56 overflow-visible ${className}`} aria-hidden>
      <defs>
        <linearGradient id={id} x1="0" x2="0" y1="0" y2="1">
          <stop offset="0" stopColor={color} stopOpacity={0.32} />
          <stop offset="1" stopColor={color} stopOpacity={0} />
        </linearGradient>
      </defs>
      <motion.path
        d={`${line} L${W} ${H} L0 ${H} Z`}
        fill={`url(#${id})`}
        initial={{ opacity: 0 }}
        animate={{ opacity: 1 }}
        transition={{ duration: 0.8, delay: 0.4 }}
      />
      <motion.path
        d={line}
        fill="none"
        stroke={color}
        strokeWidth={2}
        strokeLinejoin="round"
        strokeLinecap="round"
        initial={{ pathLength: 0 }}
        animate={{ pathLength: 1 }}
        transition={{ duration: 1.2, ease: [0.2, 0.8, 0.2, 1] }}
      />
    </svg>
  );
}
