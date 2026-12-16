import { useEffect, useMemo, useState, type ReactNode } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import { AnimatePresence, motion } from "motion/react";
import {
  ArrowDown,
  ArrowUp,
  Ban,
  BellOff,
  Check,
  CircleCheck,
  HandCoins,
  History,
  Inbox,
  OctagonAlert,
  Plus,
  Send as SendIcon,
  ShieldCheck,
  Timer,
  TimerOff,
  Trash2,
  X,
  type LucideIcon,
} from "lucide-react";
import { api, onEvent, walletError, type IncomingRequest, type InboxStatus, type PayRequest } from "../../lib/api";
import { formatLax, formatUnits, sameAddress, shortHex } from "../../lib/format";
import { accountLabel, useWallet } from "../../lib/wallet";
import { useContacts } from "../../lib/contacts";
import { useNode } from "../../lib/live";
import { useNow } from "../../lib/useNow";
import { dayKey, useDayLabel } from "../../lib/days";
import { STAGGER, useStagger } from "../../lib/motion";
import { ToolbarAccessory } from "../../lib/toolbar";
import { PAGE_WIDE } from "../../lib/layout";
import { useAgo, useT } from "../../i18n";
import { CardRow } from "../../components/ui/CardRow";
import { Panel } from "../../components/ui/Panel";
import { StatusTile, StatusWord, timeLeft, type Status } from "../../components/ui/StatusTile";
import { IconTile, TILE } from "../../components/ui/IconTile";
import { Counter } from "../../components/ui/Counter";
import { Drawer } from "../../components/ui/Drawer";
import { Modal } from "../../components/ui/Modal";
import { SearchField } from "../../components/ui/SearchField";
import { CopyButton, EmptySymbol, Notice } from "../../components/ui/bits";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { GroupedAddress } from "../../components/ui/AccountParts";
import {
  CancelRequestModal,
  historyAt,
  RequestChecks,
  RequestForm,
  RequestShare,
  RequestStatus,
  useExpiry,
  usePayRequests,
} from "../Wallet/PayRequest";
import { Address } from "../Wallet/common";
import { InboxSwitch } from "../Settings/PayRequests";

/** The page's three lists, each behind its summary card. */
type Tab = "pay" | "owed" | "done";

/** A row: a request the wallet made, or one to its accounts. */
type Item =
  | { kind: "mine"; key: string; r: PayRequest; status: Status; time: number }
  | { kind: "in"; key: string; r: IncomingRequest; status: Status; time: number };

/** What a row opens in the inspector. */
type Pick = { kind: "mine"; id: string } | { kind: "in"; id: string; sender: string } | null;

/** What became of a request to the wallet, as its tile shows it. */
function incomingStatus(r: IncomingRequest, now: number): Status {
  switch (r.state) {
    case "new":
      return r.exp * 1000 <= now ? "expired" : "open";
    case "sending":
    case "paid":
      return "paid";
    default:
      return r.state;
  }
}

/** The total of some requests' amounts, in wei. */
const total = (items: Item[]) => items.reduce((n, i) => n + BigInt(i.r.amountWei), 0n);

/**
 * PaymentsPage is where payment requests are, every account's
 * (docs/payment-requests-spec.md §13.2), as three lists behind three
 * summary cards: those asking the wallet's accounts to pay, those the
 * wallet made still waiting on a payment, and those done with. Each row
 * opens in an inspector over the list; hovered, it offers what's done
 * with it in place. New request, in the toolbar (or opened as
 * /payments?new=1, as Receive does), opens a sheet that asks for an
 * amount, of anyone or of one address, and turns into the request made.
 * Accounts whose inbox waits on the user are offered above it all.
 */
export default function PaymentsPage() {
  const t = useT();
  const { info, account } = useWallet();
  const { byAddress } = useContacts();
  const [params, setParams] = useSearchParams();
  const now = useNow(15_000);
  const [creating, setCreating] = useState(false);
  // Opened to make one, while already here
  const asked = params.get("new");
  useEffect(() => {
    if (!asked) return;
    setCreating(true);
    setParams({}, { replace: true });
  }, [asked, setParams]);

  const { list: mine, refresh } = usePayRequests("");
  const { list: incoming, refresh: refreshIncoming } = useIncoming();
  const refreshAll = () => {
    refresh();
    refreshIncoming();
  };

  // Paid since last seen, as the page first showed them, and any paid while it shows: the sidebar's badge goes
  const [fresh, setFresh] = useState<Set<string>>(new Set());
  useEffect(() => {
    const ids = (mine ?? []).filter((r) => r.paid && !r.paidSeen).map((r) => r.id);
    if (ids.length === 0) return;
    setFresh((f) => new Set([...f, ...ids]));
    api.paySeen(ids).catch(() => {});
  }, [mine]);

  const lists = useMemo(() => {
    const pay: Item[] = [];
    const owed: Item[] = [];
    const done: Item[] = [];
    for (const r of incoming ?? []) {
      const status = incomingStatus(r, now);
      const item: Item = { kind: "in", key: `in:${r.sender}:${r.id}`, r, status, time: r.received };
      (status === "open" ? pay : done).push(item);
    }
    for (const r of mine ?? []) {
      const time =
        r.paid && (r.state === "paid" || r.state === "settled")
          ? r.paid.timestamp
          : r.state === "expired"
            ? r.exp
            : r.created;
      const item: Item = { kind: "mine", key: `mine:${r.id}`, r, status: r.state, time };
      // Still waiting on a payment, or on the user to say which transfer paid it
      const waiting =
        r.state === "open" || r.state === "paying" || r.candidates.length > 0 || (r.claimNotFound && !r.paid);
      (waiting ? owed : done).push(item);
    }
    // Newest first; to pay, contacts' first within a day (§11.2)
    const newest = (a: Item, b: Item) => b.time - a.time;
    pay.sort((a, b) => {
      if (dayKey(a.time) !== dayKey(b.time)) return newest(a, b);
      const ca = byAddress(a.r.to) ? 0 : 1;
      const cb = byAddress(b.r.to) ? 0 : 1;
      return ca - cb || newest(a, b);
    });
    owed.sort(newest);
    done.sort(newest);
    return { pay, owed, done };
  }, [incoming, mine, now, byAddress]);

  // First shown on what's to pay if anything is, else what's owed
  const [tab, setTab] = useState<Tab | null>(null);
  const loaded = mine !== null && incoming !== null;
  useEffect(() => {
    if (!loaded || tab !== null) return;
    // What needs paying first, then what was paid since last seen, else what's still owed
    setTab(lists.pay.length > 0 ? "pay" : (mine ?? []).some((r) => r.paid && !r.paidSeen) ? "done" : "owed");
  }, [loaded, tab, lists.pay.length, mine]);

  const [pick, setPick] = useState<Pick>(null);
  const picked =
    pick?.kind === "mine"
      ? (mine?.find((r) => r.id === pick.id) ?? null)
      : pick?.kind === "in"
        ? (incoming?.find((r) => r.id === pick.id && r.sender === pick.sender) ?? null)
        : null;
  const [cancel, setCancel] = useState<PayRequest | null>(null);

  if (!info) return null;
  const owner = (address: string) => {
    const own = info.accounts.find((a) => sameAddress(a.address, address));
    return own ? accountLabel(own, info.accounts, t) : shortHex(address, 8, 6);
  };

  // Received through requests this month, for the Done card
  const month = new Date(now);
  const monthStart = new Date(month.getFullYear(), month.getMonth(), 1).getTime() / 1000;
  const thisMonth = total(
    lists.done.filter(
      (i) => i.kind === "mine" && i.r.paid && i.r.paid.timestamp >= monthStart && i.status !== "cancelled",
    ),
  );

  return (
    <div className={`flex flex-col gap-6 p-5 ${PAGE_WIDE}`}>
      <ToolbarAccessory>
        <NewRequestButton onClick={() => setCreating(true)} />
      </ToolbarAccessory>
      <PendingInboxes />
      {loaded && tab && (
        <>
          <div role="tablist" className="grid grid-cols-1 gap-3 sm:grid-cols-3">
            <SummaryCard
              active={tab === "pay"}
              onClick={() => setTab("pay")}
              color={TILE.blue}
              icon={ArrowUp}
              count={lists.pay.length}
              label={t("payreq.in.toPay")}
              line={`${formatLax(total(lists.pay).toString(), 2)} LAX`}
            />
            <SummaryCard
              active={tab === "owed"}
              onClick={() => setTab("owed")}
              color={TILE.green}
              icon={ArrowDown}
              count={lists.owed.length}
              label={t("payreq.tab.owed")}
              line={`${formatLax(total(lists.owed).toString(), 2)} LAX`}
            />
            <SummaryCard
              active={tab === "done"}
              onClick={() => setTab("done")}
              color={TILE.gray}
              icon={Check}
              count={lists.done.length}
              dot={lists.done.some((i) => i.kind === "mine" && fresh.has(i.r.id))}
              label={t("payreq.tab.done")}
              line={t("payreq.tab.thisMonth", { amount: formatLax(thisMonth.toString(), 2) })}
            />
          </div>
          <AnimatePresence mode="wait" initial={false}>
            <motion.div
              key={tab}
              initial={{ opacity: 0, y: 6 }}
              animate={{ opacity: 1, y: 0 }}
              exit={{ opacity: 0, y: -4, transition: { duration: 0.12 } }}
              transition={{ type: "spring", bounce: 0, visualDuration: 0.3 }}
              className="flex flex-col gap-5"
            >
              <TabList
                tab={tab}
                items={lists[tab]}
                fresh={fresh}
                owner={owner}
                unchecked={(mine ?? []).some((r) => r.unchecked && (r.state === "open" || r.state === "paying"))}
                onOpen={(i) =>
                  setPick(
                    i.kind === "mine" ? { kind: "mine", id: i.r.id } : { kind: "in", id: i.r.id, sender: i.r.sender },
                  )
                }
                onCancel={setCancel}
                onNew={() => setCreating(true)}
                refresh={refreshAll}
              />
            </motion.div>
          </AnimatePresence>
        </>
      )}

      <Drawer
        open={!!picked}
        onClose={() => setPick(null)}
        width="max-w-md"
        title={
          !picked
            ? ""
            : pick?.kind === "mine"
              ? (picked as PayRequest).memo || t("payreq.made.title")
              : (byAddress(picked.to)?.name ?? t("payreq.review.title"))
        }
        meta={
          !picked
            ? undefined
            : pick?.kind === "mine"
              ? owner(picked.to)
              : t("payreq.review.asks", { account: owner((picked as IncomingRequest).payer) })
        }
      >
        {picked && pick?.kind === "mine" && (
          <RequestDetail
            request={picked as PayRequest}
            refresh={refreshAll}
            onCancel={() => setCancel(picked as PayRequest)}
            onRemoved={() => setPick(null)}
          />
        )}
        {picked && pick?.kind === "in" && (
          <IncomingDetail request={picked as IncomingRequest} onDone={() => setPick(null)} onChanged={refreshAll} />
        )}
      </Drawer>

      <NewRequestSheet
        open={creating}
        account={account}
        mine={mine}
        onClose={() => setCreating(false)}
        onMade={() => {
          refresh();
          setTab("owed");
        }}
      />
      <CancelRequestModal
        request={cancel}
        onClose={() => setCancel(null)}
        onDone={() => {
          setCancel(null);
          refresh();
        }}
      />
    </div>
  );
}

/** useIncoming reads the requests to the wallet's accounts, again as the head moves, as one comes in, and every few seconds. */
function useIncoming() {
  const head = useNode()?.currentBlock ?? 0;
  const [list, setList] = useState<IncomingRequest[] | null>(null);
  const [tick, setTick] = useState(0);
  useEffect(() => {
    const id = setInterval(() => setTick((n) => n + 1), 10_000);
    const off = onEvent("payrequests", () => setTick((n) => n + 1));
    return () => {
      clearInterval(id);
      off();
    };
  }, []);
  useEffect(() => {
    let alive = true;
    api.payIncoming().then(
      (l) => alive && setList(l ?? []),
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [head, tick]);
  return { list, refresh: () => setTick((n) => n + 1) };
}

/** NewRequestButton is the page's main action, in the toolbar: a filled capsule, as the title bar's Update is. */
function NewRequestButton({ onClick }: { onClick: () => void }) {
  const t = useT();
  return (
    <motion.button
      type="button"
      onClick={onClick}
      whileTap={{ scale: 0.96 }}
      className="no-drag btn btn-primary btn-sm px-3.5 font-semibold shadow-[0_4px_14px_-4px_color-mix(in_oklab,var(--brand-fill),transparent_30%)]"
    >
      <Plus className="size-4" strokeWidth={2.5} />
      {t("payreq.new")}
    </motion.button>
  );
}

/**
 * SummaryCard is one of the page's three lists, as a smart list atop
 * Reminders: its tile, how many it holds, gliding as that changes, its
 * name and what it comes to. It's the list's tab: chosen, it's ringed in
 * its colour.
 */
function SummaryCard({
  active,
  onClick,
  color,
  icon,
  count,
  label,
  line,
  dot,
}: {
  active: boolean;
  onClick: () => void;
  color: string;
  icon: LucideIcon;
  count: number;
  label: string;
  line: string;
  /** Something in it not seen yet: a request paid since the page was last open. */
  dot?: boolean;
}) {
  return (
    <motion.button
      type="button"
      role="tab"
      aria-selected={active}
      onClick={onClick}
      whileTap={{ scale: 0.98 }}
      className="flex flex-col gap-2.5 rounded-2xl border bg-surface p-3.5 text-left shadow-[var(--shadow-panel)] transition-[border-color,box-shadow] duration-200 hover:bg-hover"
      style={
        active
          ? {
              borderColor: `color-mix(in oklab, ${color}, transparent 45%)`,
              boxShadow: `0 0 0 3px color-mix(in oklab, ${color}, transparent 82%), var(--shadow-panel)`,
            }
          : undefined
      }
    >
      <span className="flex items-center justify-between">
        <span className="relative">
          <IconTile icon={icon} color={color} />
          <AnimatePresence>
            {dot && (
              <motion.span
                className="absolute -top-1 -right-1 size-2.5 rounded-full bg-info ring-2 ring-surface"
                initial={{ scale: 0 }}
                animate={{ scale: 1 }}
                exit={{ scale: 0 }}
              />
            )}
          </AnimatePresence>
        </span>
        <Counter value={count} format={(v) => String(Math.round(v))} className="text-2xl font-bold" />
      </span>
      <span className="flex flex-col">
        <span className="text-sm font-medium text-muted-foreground">{label}</span>
        <span className="truncate text-sm text-muted-foreground tabular-nums">{line}</span>
      </span>
    </motion.button>
  );
}

/**
 * TabList is the chosen card's list: its rows by day, as the History's
 * are; Done's with a search, as it grows. Empty, each says so in its own
 * words: nothing to pay is good news, nothing owed offers to ask.
 */
function TabList({
  tab,
  items,
  fresh,
  owner,
  unchecked,
  onOpen,
  onCancel,
  onNew,
  refresh,
}: {
  tab: Tab;
  items: Item[];
  fresh: Set<string>;
  owner: (address: string) => string;
  unchecked: boolean;
  onOpen: (i: Item) => void;
  onCancel: (r: PayRequest) => void;
  onNew: () => void;
  refresh: () => void;
}) {
  const t = useT();
  const stagger = useStagger();
  const now = useNow(15_000);
  const dayLabel = useDayLabel();
  const { byAddress } = useContacts();
  const [query, setQuery] = useState("");
  const [error, setError] = useState<string | null>(null);
  const act = async (f: () => Promise<void>) => {
    setError(null);
    try {
      await f();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      refresh();
    }
  };

  const q = query.trim().toLowerCase();
  const shown =
    tab === "done" && q
      ? items.filter((i) =>
          [
            i.r.memo,
            i.r.to,
            byAddress(i.r.to)?.name ?? "",
            owner(i.kind === "in" ? i.r.payer : i.r.to),
            formatUnits(i.r.amountWei, 18),
          ]
            .join(" ")
            .toLowerCase()
            .includes(q),
        )
      : items;

  if (items.length === 0) {
    const empty = {
      pay: { icon: CircleCheck, tone: "text-good", title: t("payreq.empty.payTitle"), desc: t("payreq.empty.payDesc") },
      owed: {
        icon: HandCoins,
        tone: "text-brand",
        title: t("payreq.empty.owedTitle"),
        desc: t("payreq.empty.owedDesc"),
      },
      done: {
        icon: History,
        tone: "text-muted-foreground",
        title: t("payreq.empty.doneTitle"),
        desc: t("payreq.empty.doneDesc"),
      },
    }[tab];
    return (
      <motion.div {...stagger} className="flex flex-col items-center gap-4 px-6 py-14 text-center">
        <motion.div variants={STAGGER.item}>
          <EmptySymbol icon={empty.icon} className={`size-11 ${empty.tone}`} />
        </motion.div>
        <motion.div variants={STAGGER.item} className="flex max-w-sm flex-col gap-1">
          <h2 className="text-lg font-semibold tracking-tight">{empty.title}</h2>
          <p className="text-muted-foreground">{empty.desc}</p>
        </motion.div>
        {tab === "owed" && (
          <motion.div variants={STAGGER.item}>
            <button type="button" className="btn btn-primary btn-lg min-w-40" onClick={onNew}>
              <Plus className="size-4" />
              {t("payreq.empty.request")}
            </button>
          </motion.div>
        )}
      </motion.div>
    );
  }

  // By the day each falls on, in the order given
  const days: { key: string; time: number; items: Item[] }[] = [];
  for (const i of shown) {
    const key = dayKey(i.time);
    const last = days[days.length - 1];
    if (last?.key === key) last.items.push(i);
    else days.push({ key, time: i.time, items: [i] });
  }

  return (
    <>
      {tab === "done" && (
        <SearchField
          value={query}
          onChange={(e) => setQuery(e.target.value)}
          onClear={() => setQuery("")}
          clearLabel={t("common.clear")}
          placeholder={t("payreq.search")}
          aria-label={t("payreq.search")}
        />
      )}
      {tab === "owed" && unchecked && <Notice tone="info">{t("payreq.list.unchecked")}</Notice>}
      {error && <Notice tone="critical">{error}</Notice>}
      {shown.length === 0 && (
        <p className="py-10 text-center text-muted-foreground">{t("payreq.search.none", { query: query.trim() })}</p>
      )}
      {days.map((d) => (
        <section key={d.key} className="flex flex-col gap-2">
          <h3 className="px-1 text-sm font-medium text-muted-foreground">{dayLabel(d.time, now)}</h3>
          <Panel className="overflow-hidden">
            <motion.ul {...stagger} className="flex flex-col divide-y divide-border">
              {d.items.map((i) => (
                <motion.li variants={STAGGER.item} key={i.key} layout="position" className="flex flex-col">
                  <PaymentRow
                    item={i}
                    now={now}
                    fresh={i.kind === "mine" && fresh.has(i.r.id)}
                    owner={owner}
                    onOpen={() => onOpen(i)}
                    onCancel={onCancel}
                    act={act}
                  />
                  {/* What needs the user under it: a claimed payment not found, transfers to confirm */}
                  {i.kind === "mine" && tab === "owed" && <RequestChecks request={i.r} act={act} now={now} />}
                </motion.li>
              ))}
            </motion.ul>
          </Panel>
        </section>
      ))}
    </>
  );
}

/**
 * PaymentRow is a request's row: a request the wallet made led by its
 * status tile, one to the wallet by its requester's avatar with the status
 * on its corner; what it's for, then the state's word in its colour and
 * when; the amount at its end. The whole row opens it; hovered (or a
 * control in it focused), the amount gives way to what's done with it
 * there: pay or decline, copy its link or stop following it, see its
 * payment or remove it.
 */
function PaymentRow({
  item: i,
  now,
  fresh,
  owner,
  onOpen,
  onCancel,
  act,
}: {
  item: Item;
  now: number;
  fresh: boolean;
  owner: (address: string) => string;
  onOpen: () => void;
  onCancel: (r: PayRequest) => void;
  act: (f: () => Promise<void>) => void;
}) {
  const t = useT();
  const ago = useAgo();
  const navigate = useNavigate();
  const { info, select } = useWallet();
  const { byAddress } = useContacts();

  const word = (
    <StatusWord status={i.status}>
      {t(i.kind === "in" && i.status === "open" ? "payreq.in.toPay" : `payreq.state.${i.status}`)}
    </StatusWord>
  );
  // When, after the state's word: since it was paid or ran out, or until it runs out
  const when =
    i.status === "paid" || i.status === "settled"
      ? i.kind === "mine" && i.r.paid
        ? ago(i.r.paid.timestamp, now)
        : ago(i.time, now)
      : i.status === "cancelled" && i.kind === "mine"
        ? t("payreq.list.cancelled")
        : i.r.exp * 1000 <= now
          ? ago(i.r.exp, now)
          : t("payreq.expires", { when: ago(i.r.exp, now) });

  let lead: ReactNode;
  let title: ReactNode;
  let sub: ReactNode[];
  let actions: ReactNode = null;
  if (i.kind === "mine") {
    const r = i.r;
    lead = (
      <StatusTile
        status={i.status}
        remaining={i.status === "open" ? timeLeft(r.created, r.exp, now) : undefined}
        dot={fresh}
      />
    );
    title = <span className="truncate">{r.memo || t("payreq.made.title")}</span>;
    sub = [owner(r.to), when];
    const paid = r.paid && (r.state === "paid" || r.state === "settled") ? r.paid : null;
    const live = r.state === "open" || r.state === "paying";
    const removable = !live && r.candidates.length === 0;
    actions = (
      <>
        {live && <CopyButton value={r.uri} label flat className="btn-sm" />}
        {live && (
          <button type="button" className="btn btn-flat btn-sm" onClick={() => onCancel(r)}>
            <Ban className="size-3.5" />
            {t("payreq.list.cancel")}
          </button>
        )}
        {paid && (
          <button type="button" className="btn btn-tinted btn-sm" onClick={() => navigate(historyAt(r.to, paid.tx))}>
            <History className="size-3.5" />
            {t("payreq.viewPayment")}
          </button>
        )}
        {removable && (
          <button
            type="button"
            className="btn btn-flat btn-sm hover:text-critical-ink"
            onClick={() => act(() => api.payRequestRemove(r.id))}
          >
            <Trash2 className="size-3.5" />
            {t("payreq.list.remove")}
          </button>
        )}
      </>
    );
  } else {
    const r = i.r;
    const contact = byAddress(r.to);
    lead = (
      <span className="relative shrink-0 p-1">
        <AddressAvatar address={r.to} size={32} />
        <StatusTile status={i.status} small className="absolute right-0 bottom-0" />
      </span>
    );
    // A contact by name; anyone else by the whole address, grouped as a card number, shortened where the row is narrow, and said not to be one (§7.4)
    title = contact ? (
      <span className="truncate">{contact.name}</span>
    ) : (
      <span className="flex min-w-0 items-center gap-2">
        <span className="min-w-0 truncate">
          <GroupedAddress address={r.to} className="hidden @md:inline" />
          <GroupedAddress address={r.to} ends={2} className="@md:hidden" />
        </span>
        <span className="shrink-0 rounded-md bg-warn/15 px-1.5 py-px text-[11px] font-semibold text-warn-ink">
          {t("payreq.notContact")}
        </span>
      </span>
    );
    sub = [r.memo, t("payreq.in.asks", { account: owner(r.payer) }), i.status === "paid" ? "" : when];
    if (i.status === "open") {
      const payer = info?.accounts.find((a) => sameAddress(a.address, r.payer));
      actions = (
        <>
          <button
            type="button"
            className="btn btn-flat btn-sm"
            onClick={() => act(() => api.payIncomingDecline(r.id, r.sender))}
          >
            {t("payreq.in.decline")}
          </button>
          <button
            type="button"
            className="btn btn-primary btn-sm"
            onClick={async () => {
              // From the account asked, its recipient and amount locked to the request
              if (payer) await select(payer.id);
              navigate(`/send?pay=${encodeURIComponent(r.uri)}`);
            }}
          >
            {t("payreq.payAmount", { amount: formatLax(r.amountWei, 6) })}
          </button>
        </>
      );
    } else if (r.tx) {
      actions = (
        <button
          type="button"
          className="btn btn-tinted btn-sm"
          onClick={() => navigate(historyAt(r.paidFrom || r.payer, r.tx!))}
        >
          <History className="size-3.5" />
          {t("payreq.viewPayment")}
        </button>
      );
    }
  }

  return (
    <div className="group relative flex items-center gap-3.5 px-4 py-3 transition-colors hover:bg-hover">
      {/* The whole row opens it; its actions sit above this */}
      <button
        type="button"
        onClick={onOpen}
        aria-label={t("payreq.open")}
        className="absolute inset-0 focus-visible:-outline-offset-2"
      />
      <span className="pointer-events-none">{lead}</span>
      <div className="pointer-events-none min-w-0 flex-1">
        <div className="@container font-medium">{title}</div>
        <div className="truncate text-sm text-muted-foreground tabular-nums">
          {word}
          {fresh && <span className="sr-only"> · {t("payreq.list.new")}</span>}
          {sub.filter(Boolean).map((s, n) => (
            <span key={n}> · {s}</span>
          ))}
        </div>
      </div>
      {/* The amount, and in its place on hover what's done with it there */}
      <div className="grid shrink-0 items-center justify-items-end [&>*]:col-start-1 [&>*]:row-start-1">
        <div
          className={`pointer-events-none font-semibold tabular-nums transition-[opacity,translate] duration-200 ease-[cubic-bezier(0.2,0.8,0.2,1)] ${
            actions
              ? "group-focus-within:-translate-y-1 group-focus-within:opacity-0 group-hover:-translate-y-1 group-hover:opacity-0"
              : ""
          } ${i.status === "cancelled" || i.status === "dismissed" ? "text-muted-foreground" : ""}`}
        >
          {formatLax(i.r.amountWei, 6)} <span className="font-normal text-muted-foreground">LAX</span>
        </div>
        {actions && (
          <div className="pointer-events-none relative flex translate-y-1 items-center gap-1.5 opacity-0 transition-[opacity,translate] duration-250 ease-[cubic-bezier(0.2,0.8,0.2,1)] group-focus-within:pointer-events-auto group-focus-within:translate-y-0 group-focus-within:opacity-100 group-focus-within:delay-50 group-hover:pointer-events-auto group-hover:translate-y-0 group-hover:opacity-100 group-hover:delay-50">
            {actions}
          </div>
        )}
      </div>
    </div>
  );
}

/**
 * PendingInboxes is the banner above the page for the accounts whose
 * payment inbox waits on the user, as Settings offers them: one whose
 * public key its announcement would show for the first time, or a
 * hardware wallet's, which its device confirms. The others open on their
 * own. Nothing while there are none, and gone once each is answered.
 */
function PendingInboxes() {
  const t = useT();
  const { info } = useWallet();
  const [pending, setPending] = useState<InboxStatus[]>([]);
  const [tick, setTick] = useState(0);
  useEffect(() => {
    let alive = true;
    api.inboxesPending().then(
      (l) => alive && setPending(l ?? []),
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [tick]);
  const accounts = info?.accounts ?? [];
  const rows = pending
    .map((p) => accounts.find((a) => sameAddress(a.address, p.account)))
    .filter((a): a is NonNullable<typeof a> => !!a);
  return (
    <AnimatePresence initial={false}>
      {rows.length > 0 && (
        <motion.div
          initial={{ opacity: 0, height: 0 }}
          animate={{ opacity: 1, height: "auto" }}
          exit={{ opacity: 0, height: 0 }}
          className="overflow-hidden"
        >
          <div className="overflow-hidden rounded-2xl border border-info/35 bg-info/[0.07]">
            <div className="flex items-start gap-3 px-4 pt-3.5 pb-1">
              <IconTile icon={Inbox} color={TILE.blue} />
              <div className="flex min-w-0 flex-col gap-0.5">
                <span className="font-medium">{t("payreq.pending.title")}</span>
                <span className="text-sm text-muted-foreground">{t("payreq.pending.desc")}</span>
              </div>
            </div>
            <div className="flex flex-col divide-y divide-info/20">
              {rows.map((a) => (
                <InboxSwitch
                  key={a.id}
                  account={a}
                  label={accountLabel(a, accounts, t)}
                  relays={1}
                  onChange={() => setTick((n) => n + 1)}
                />
              ))}
            </div>
          </div>
        </motion.div>
      )}
    </AnimatePresence>
  );
}

/**
 * RequestDetail is a request the wallet made, in the inspector: to share
 * (its amount, QR code and link), what became of it and what needs the
 * user, then what's done with it: stop following it while it's live,
 * remove it once done.
 */
function RequestDetail({
  request: r,
  refresh,
  onCancel,
  onRemoved,
}: {
  request: PayRequest;
  refresh: () => void;
  onCancel: () => void;
  onRemoved: () => void;
}) {
  const t = useT();
  const [error, setError] = useState<string | null>(null);
  const live = r.state === "open" || r.state === "paying";
  const removable = !live && r.candidates.length === 0;
  return (
    <div className="flex flex-col gap-5 px-5 pt-2 pb-5">
      <RequestShare request={r} />
      <RequestStatus request={r} refresh={refresh} />
      {error && <Notice tone="critical">{error}</Notice>}
      {(live || removable) && (
        <div className="flex justify-center gap-2">
          {live && (
            <button type="button" className="btn btn-flat" onClick={onCancel}>
              <Ban className="size-3.5" />
              {t("payreq.list.cancel")}
            </button>
          )}
          {removable && (
            <button
              type="button"
              className="btn btn-flat hover:text-critical-ink"
              onClick={async () => {
                setError(null);
                try {
                  await api.payRequestRemove(r.id);
                  onRemoved();
                } catch (e) {
                  setError(walletError(e, t));
                } finally {
                  refresh();
                }
              }}
            >
              <Trash2 className="size-3.5" />
              {t("payreq.list.remove")}
            </button>
          )}
        </div>
      )}
    </div>
  );
}

/**
 * IncomingDetail is a request to one of the wallet's accounts, in the
 * inspector, to review before paying it: what it asks, large, the whole
 * address it pays, to check, and that it came from that address's inbox
 * (§7.3, checked as it arrived). Pay opens Send with its recipient and
 * amount locked, from the account asked; it can also be declined (the
 * requester is told), dismissed (they aren't) or its requester muted.
 * Paid, it links to its payment.
 */
function IncomingDetail({
  request: r,
  onDone,
  onChanged,
}: {
  request: IncomingRequest;
  onDone: () => void;
  onChanged: () => void;
}) {
  const t = useT();
  const stagger = useStagger();
  const navigate = useNavigate();
  const { info, select } = useWallet();
  const { expired, relative, at } = useExpiry(r.exp);
  const now = useNow(15_000);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const payer = info?.accounts.find((a) => sameAddress(a.address, r.payer));
  const status = incomingStatus(r, now);
  const open = status === "open";

  const pay = async () => {
    // From the account asked, its recipient and amount locked to the request
    if (payer) await select(payer.id);
    navigate(`/send?pay=${encodeURIComponent(r.uri)}`);
  };
  const act = async (f: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await f();
      onChanged();
      onDone();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-5 px-5 pt-2 pb-5">
      <motion.div {...stagger} className="flex flex-col items-center gap-4 text-center">
        <motion.div variants={STAGGER.item} className="flex flex-col items-center gap-2.5">
          <span className="relative p-1">
            <AddressAvatar address={r.to} size={48} />
            <StatusTile status={status} small className="absolute right-0 bottom-0" />
          </span>
          <span className="flex items-baseline gap-2">
            <span className="text-4xl font-semibold tracking-tight tabular-nums">{formatUnits(r.amountWei, 18)}</span>
            <span className="text-xl font-medium text-muted-foreground">LAX</span>
          </span>
          {/* Made safe by the backend: plain text, never a link (§7.4) */}
          {r.memo && <span className="selectable max-w-sm break-words text-muted-foreground">{r.memo}</span>}
        </motion.div>
        <motion.div variants={STAGGER.item} className="flex flex-col items-center gap-1.5">
          <span className="text-sm text-muted-foreground">{t("payreq.review.to")}</span>
          <Address value={r.to} className="max-w-sm text-[15px] leading-relaxed" />
        </motion.div>
      </motion.div>

      <div className="flex flex-col divide-y divide-border overflow-hidden rounded-xl border bg-surface/60">
        {status === "paid" ? (
          <CardRow
            inPanel
            tone="good"
            icon={CircleCheck}
            title={t("payreq.review.paidTitle")}
            desc={t("payreq.review.paid")}
            action={
              r.tx && (
                <button
                  type="button"
                  className="btn btn-tinted shrink-0"
                  onClick={() => navigate(historyAt(r.paidFrom || r.payer, r.tx!))}
                >
                  <History className="size-3.5" />
                  {t("payreq.viewPayment")}
                </button>
              )
            }
          />
        ) : status === "declined" || status === "dismissed" || status === "cancelled" ? (
          <CardRow inPanel tone="info" icon={Ban} desc={t(`payreq.state.${status}`)} />
        ) : (
          <>
            <CardRow
              inPanel
              tone="good"
              icon={ShieldCheck}
              title={t("payreq.review.verifiedTitle")}
              desc={t("payreq.review.verified")}
            />
            <CardRow
              inPanel
              tone={expired ? "warn" : "info"}
              icon={expired ? TimerOff : Timer}
              title={expired ? t("payreq.pay.expiredTitle") : t("payreq.expires", { when: relative })}
              desc={expired ? t("payreq.pay.expired", { at }) : t("payreq.expiresAt", { at })}
            />
          </>
        )}
        {error && (
          <CardRow inPanel tone="critical" icon={OctagonAlert} title={t("payreq.review.failed")} desc={error} />
        )}
      </div>

      {open && (
        <div className="flex flex-col items-stretch gap-3">
          <button type="button" className="btn btn-primary btn-lg" onClick={pay}>
            <SendIcon className="size-4" />
            {t("payreq.payAmount", { amount: formatLax(r.amountWei, 6) })}
          </button>
          <div className="flex flex-wrap justify-center gap-2">
            <button
              type="button"
              className="btn btn-flat"
              disabled={busy}
              onClick={() => act(() => api.payIncomingDecline(r.id, r.sender))}
            >
              <Ban className="size-3.5" />
              {t("payreq.in.decline")}
            </button>
            <button
              type="button"
              className="btn btn-flat"
              disabled={busy}
              onClick={() => act(() => api.payIncomingDismiss(r.id, r.sender))}
            >
              <X className="size-3.5" />
              {t("payreq.in.dismiss")}
            </button>
            <button
              type="button"
              className="btn btn-flat"
              disabled={busy}
              onClick={() => act(() => api.payMute(r.payer, r.to))}
            >
              <BellOff className="size-3.5" />
              {t("payreq.in.mute")}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

/**
 * NewRequestSheet makes a request: the form, then, once made, the request
 * to share in its place, the sheet gliding between their heights. Closed,
 * the new row is in Owed to you.
 */
function NewRequestSheet({
  open,
  account,
  mine,
  onClose,
  onMade,
}: {
  open: boolean;
  account: ReturnType<typeof useWallet>["account"];
  mine: PayRequest[] | null;
  onClose: () => void;
  onMade: () => void;
}) {
  const t = useT();
  const [made, setMade] = useState<PayRequest | null>(null);
  // The request as the list now has it, so the sheet follows what becomes of it
  const shown = made ? (mine?.find((r) => r.id === made.id) ?? made) : null;
  const close = () => {
    onClose();
    setMade(null);
  };
  return (
    <Modal
      open={open}
      onClose={close}
      title={shown ? t("payreq.made.title") : t("payreq.new")}
      icon={<HandCoins className="size-4" />}
    >
      {shown ? (
        <motion.div initial={{ opacity: 0, scale: 0.98 }} animate={{ opacity: 1, scale: 1 }}>
          <div className="flex flex-col gap-5 px-5 pt-4 pb-5">
            <RequestShare request={shown} />
          </div>
          <div className="flex justify-end gap-2 border-t border-border bg-surface/60 px-5 py-3">
            <button type="button" className="btn btn-primary" onClick={close} autoFocus>
              {t("common.done")}
            </button>
          </div>
        </motion.div>
      ) : account ? (
        <RequestForm
          account={account}
          onCancel={close}
          onMade={(r) => {
            setMade(r);
            onMade();
          }}
        />
      ) : (
        <div className="px-5 pt-4 pb-5">
          <Notice tone="info">{t("wallet.noAccount")}</Notice>
        </div>
      )}
    </Modal>
  );
}
