import { useEffect, useRef, useState } from "react";
import { AnimatePresence, motion } from "motion/react";
import { ArrowLeft, ChevronRight, Loader2, Plus, ShieldCheck } from "lucide-react";
import { useLocation, useNavigate } from "react-router-dom";
import { api, BackendError, walletError, type PQActivationQuote, type WalletAccount } from "../../lib/api";
import { formatBalance, formatLax, sameAddress } from "../../lib/format";
import { useNode } from "../../lib/live";
import { SPRING, STAGGER } from "../../lib/motion";
import { accountLabel, useBalances, usePQAvailable, useWallet } from "../../lib/wallet";
import { useT } from "../../i18n";
import { useSettingsSheet } from "../../lib/settingsSheet";
import { Meter, Notice } from "../../components/ui/bits";
import { Swapping } from "../../components/ui/Swapping";
import { Property, Rows } from "../../components/ui/Panel";
import { RadioMark } from "../../components/ui/Choice";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { Balance } from "../../components/ui/AccountParts";
import { useFinality } from "../../lib/finality";
import { startAccountCreate, useAccountCreating } from "../../lib/accountCreating";
import { canPay, useDefaultName } from "./accountActions";
import { FundReserveModal } from "./FundReserve";

/** lax is an amount as a review shows it: to the millionth of a LAX. */
const lax = (wei: string) => formatLax(wei, 6);
/** about is what it takes, rounded up to the ten-thousandth: never less than it is. */
const about = (wei: bigint) => {
  const step = 10n ** 14n;
  return formatLax((((wei + step - 1n) / step) * step).toString(), 4);
};

/** Codes that say the account isn't what the card showed: read it again, and the card follows. */
const STALE = new Set(["pq.err.alreadyActive", "pq.err.alreadyWatch", "pq.err.deploying"]);

/**
 * Codes that won't change by reading again as the node moves on (no
 * contracts on this network, a retired entry, an account gone): read again
 * only when asked.
 */
const PERMANENT = new Set([
  "pq.err.noDeployment",
  "pq.err.deprecated",
  "pq.err.codeMismatch",
  "pq.err.unknown",
  "pq.err.alreadyActive",
  "pq.err.alreadyWatch",
]);

/** notActivated reports whether a quantum-safe account isn't activated yet: its Overview is the activation's. */
export const notActivated = (a: WalletAccount) =>
  a.kind === "pq" && (a.pq?.state === "created" || a.pq?.state === "deploying");

/**
 * useOpenActivation takes the user to a new quantum-safe account's
 * Overview, its activation open: where a flow that made one ends.
 */
export function useOpenActivation() {
  const navigate = useNavigate();
  const { setOpen } = useSettingsSheet();
  return (id: string) => {
    setOpen(false);
    navigate("/", { state: { activate: id } });
  };
}

/**
 * ActivationCost is what activating takes: the amount it's suggested to
 * bring in, and that with the fee and fee reserve; or why it couldn't be
 * read, with the way to read it again.
 */
type ActivationCost = {
  amount: string | null;
  needed: bigint | null;
  error: string | null;
  /** Being read again, after it failed. */
  loading: boolean;
  retry: () => void;
};

/**
 * useActivationCost reads what activating an account takes, priced from
 * one of the accounts that could pay: about the same from any. Read once;
 * after a failure again as the node moves on (every few hundred blocks
 * while syncing), and when asked.
 */
function useActivationCost(account: WalletAccount): ActivationCost {
  const t = useT();
  const { info } = useWallet();
  const node = useNode();
  const [cost, setCost] = useState<Pick<ActivationCost, "amount" | "needed" | "error"> & { permanent?: boolean }>({
    amount: null,
    needed: null,
    error: null,
  });
  const [loading, setLoading] = useState(false);
  const [tries, setTries] = useState(0);
  const first = (info?.accounts ?? []).find(canPay)?.address;
  const created = account.pq?.state === "created";
  useEffect(() => {
    if (!created) return;
    let alive = true;
    setLoading(true);
    (async () => {
      try {
        const need = await api.pqActivationNeeded(account.id);
        const total = first ? (await api.pqActivationQuote(account.id, first, need)).totalWei : need;
        if (alive) setCost({ amount: need, needed: BigInt(total), error: null });
      } catch (e) {
        if (alive)
          setCost({
            amount: null,
            needed: null,
            error: walletError(e, t),
            permanent: e instanceof BackendError && PERMANENT.has(e.code ?? ""),
          });
      } finally {
        if (alive) setLoading(false);
      }
    })();
    return () => {
      alive = false;
    };
  }, [account.id, created, first, t, tries]);

  // Failed (a node stopped or syncing, say): read again as it moves on;
  // not for what reading again can't change
  const running = !!node?.running;
  const head = node?.syncing ? Math.floor(node.currentBlock / 500) : (node?.currentBlock ?? 0);
  const failed = useRef(false);
  failed.current = cost.error !== null && !cost.permanent;
  useEffect(() => {
    if (failed.current) setTries((n) => n + 1);
  }, [running, head]);

  const { amount, needed, error } = cost;
  return { amount, needed, error, loading, retry: () => setTries((n) => n + 1) };
}

/**
 * ActivationHero takes the place of a quantum-safe account's balance and
 * its Send and Receive until it's activated (docs/virtual-sphincsplus-spec.md §16.3):
 * what activating does, and "Activate account", which folds open in the
 * card to the activation itself; then, paid, that it's activating until
 * that's final.
 */
export function ActivationHero({
  account,
  balanceWei,
  reserveUnfunded,
  reserveFunding,
  reserveCancelling,
  reserveHeld,
  onChanged,
}: {
  account: WalletAccount;
  /** What its address holds already: paid to it before its activation. */
  balanceWei?: string;
  /** Activating, its fee reserve wasn't funded with it (PQAccount.reserveUnfunded). */
  reserveUnfunded?: boolean;
  /** A transfer to its fee reserve is on its way (PQAccount.reserveFunding). */
  reserveFunding?: boolean;
  /** That transfer was cancelled, and the cancel isn't final yet (PQAccount.reserveCancelling). */
  reserveCancelling?: boolean;
  /** That transfer waits behind a gap in its payer's transactions (PQAccount.reserveHeld). */
  reserveHeld?: boolean;
  /** Activated, or its fee reserve funded, from here: read the account again. */
  onChanged?: () => void;
}) {
  const t = useT();
  const { time } = useFinality();
  const location = useLocation();
  const [open, setOpen] = useState(false);
  const [funding, setFunding] = useState(false);
  // Read as the card shows, before it's opened: the fold measures what it
  // opens to as it starts, so what's in it must be there by then, or it
  // stops short and jumps the rest as it ends
  const cost = useActivationCost(account);
  const balances = useBalances();
  const { info } = useWallet();
  const available = usePQAvailable();
  // No account can pay: no balance to wait for, the way to make one shows
  const noPayer = !(info?.accounts ?? []).some(canPay);
  const ready = cost.error !== null || (cost.needed !== null && (noPayer || Object.keys(balances).length > 0));
  // Opened when a flow that made it leads here: the Overview may be showing
  // it already, behind Settings, so each arrival is looked at
  useEffect(() => {
    if ((location.state as { activate?: string } | null)?.activate === account.id) setOpen(true);
  }, [location.key, location.state, account.id]);

  if (account.pq?.state === "deploying") {
    return (
      <motion.div variants={STAGGER.item} className="flex flex-col gap-3">
        <span className="text-2xl font-semibold tracking-tight">{t("pq.state.deploying")}</span>
        <p className="max-w-xl text-muted-foreground">{t("pq.receive.activating", { time })}</p>
        <Holds balanceWei={balanceWei} />
        <Meter slow label={t("pq.state.deploying")} />
        {/* Its fee reserve wasn't funded with it: funded now, it can send once active; once funded, on its
            way, said without a block's timing: it sends once the activation is final, not before. A
            transfer to it cancelled isn't on its way: funded again once the cancel is final */}
        {reserveUnfunded && reserveFunding && !reserveCancelling && !reserveHeld && (
          <Notice tone="info">{t("pq.fund.comingActivating")}</Notice>
        )}
        {reserveUnfunded && reserveFunding && (reserveCancelling || reserveHeld) && (
          <Notice tone="info">{t(reserveHeld ? "pq.fund.heldDesc" : "pq.fund.cancelledDesc")}</Notice>
        )}
        {reserveUnfunded && !reserveFunding && (
          <Notice
            tone="info"
            action={
              <button type="button" className="btn btn-tinted" onClick={() => setFunding(true)}>
                {t("pq.fund.open")}
              </button>
            }
          >
            {t("pq.activate.reserveUnfunded")}
          </Notice>
        )}
        <FundReserveModal
          id={account.id}
          open={funding}
          onClose={() => setFunding(false)}
          onDone={() => {
            setFunding(false);
            onChanged?.();
          }}
        />
      </motion.div>
    );
  }

  return (
    <motion.div variants={STAGGER.item} className="flex flex-col gap-4">
      <div className="flex flex-col gap-1.5">
        <span className="text-2xl font-semibold tracking-tight">{t("pq.activate.heroTitle")}</span>
        <p className="max-w-xl text-muted-foreground">{t("pq.activate.heroDesc")}</p>
        <Holds balanceWei={balanceWei} />
      </div>
      {/* None can be activated on a network without the contracts (the node on another one) */}
      {!available && <Notice tone="info">{t("pq.err.noDeployment")}</Notice>}
      {available && !open && (
        <div>
          <button type="button" className="btn btn-primary btn-lg min-w-40" onClick={() => setOpen(true)}>
            <ShieldCheck className="size-4" />
            {t("pq.activate.open")}
          </button>
        </div>
      )}
      {available && open && !ready && (
        <span className="flex items-center gap-2 text-sm text-muted-foreground">
          <Loader2 className="size-3.5 animate-spin" />
          {t("pq.activate.loading")}
        </span>
      )}
      <AnimatePresence initial={false}>
        {available && open && ready && (
          <motion.div
            key="activate"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={SPRING}
            className="overflow-hidden"
          >
            <ActivatePanel
              account={account}
              cost={cost}
              balances={balances}
              onCancel={() => setOpen(false)}
              onActivated={onChanged}
            />
          </motion.div>
        )}
      </AnimatePresence>
    </motion.div>
  );
}

/**
 * Holds is what a dormant account's address holds already, paid to it
 * before its activation: it's the account's, and can be sent once it's
 * activated. Nothing while it holds nothing.
 */
function Holds({ balanceWei }: { balanceWei?: string }) {
  const t = useT();
  if (!balanceWei || BigInt(balanceWei) === 0n) return null;
  return (
    <p className="max-w-xl text-sm text-muted-foreground">
      {t("pq.activate.holds", { amount: formatBalance(balanceWei, 4) })}
    </p>
  );
}

/**
 * MakePayer is the activation's way on when the wallet has no account
 * that can pay it (activations are paid from a standard account whose key
 * is here): it says so, and makes a native account from this one's
 * recovery phrase, as the phrase's "New account from this phrase" does,
 * then opens that account's Receive to bring LAX in.
 */
function MakePayer({ account }: { account: WalletAccount }) {
  const t = useT();
  const navigate = useNavigate();
  const { refresh, select } = useWallet();
  const defaultName = useDefaultName();
  const creating = useAccountCreating();
  const busy = !!creating && !creating.error;
  // This phrase's attempt failed: why, the button trying again
  const failed = creating?.error && creating.kind === "native" && creating.seedId === account.seedId;
  const make = async () => {
    const id = await startAccountCreate("native", account.seedId, defaultName, t, refresh);
    if (!id) return;
    await select(id);
    navigate("/receive");
  };
  return (
    <>
      <Notice
        tone="info"
        action={
          <button type="button" className="btn btn-tinted" onClick={make} disabled={busy || !account.seedId}>
            {busy ? <Loader2 className="size-3.5 animate-spin" /> : <Plus className="size-3.5" />}
            {t("pq.activate.makeStandard")}
          </button>
        }
      >
        {t("pq.activate.noPayer")}
      </Notice>
      {failed && <Notice tone="critical">{creating.error}</Notice>}
    </>
  );
}

/**
 * ActivatePanel is the activation, in the card: which account pays, among
 * those holding all it takes; a review of what moves in, the fee, the fee
 * reserve and the total; then Activate. Paid, the account is activating
 * and the card says so.
 */
function ActivatePanel({
  account,
  cost,
  balances,
  onCancel,
  onActivated,
}: {
  account: WalletAccount;
  cost: ActivationCost;
  balances: Record<string, string>;
  onCancel: () => void;
  /** Paid: the account's own state is read again, with whether its fee reserve was funded. */
  onActivated?: () => void;
}) {
  const t = useT();
  const { info, refresh } = useWallet();
  const { amount, needed } = cost;
  const [from, setFrom] = useState<string | null>(null);
  const [quote, setQuote] = useState<PQActivationQuote | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const payers = (info?.accounts ?? []).filter(canPay);

  const enough = needed === null ? [] : payers.filter((a) => balances[a.id] && BigInt(balances[a.id]) >= needed);
  const chosen = enough.find((a) => a.id === from) ?? enough[0] ?? null;
  // Reviewing, the account that pays is the one the review was priced for,
  // whatever the balances do meanwhile: never another in its place
  const payer = quote ? (payers.find((a) => sameAddress(a.address, quote.from)) ?? null) : null;
  const payerHas = payer ? balances[payer.id] : undefined;
  const short = !!quote && !!payerHas && BigInt(payerHas) < BigInt(quote.totalWei);
  // Gone from the wallet while reviewed: back to choosing
  useEffect(() => {
    if (quote && !payer) setQuote(null);
  }, [quote, payer]);
  const label = (a: WalletAccount) => (info ? accountLabel(a, info.accounts, t) : a.name);

  const run = async (f: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await f();
    } catch (e) {
      setError(walletError(e, t));
      // Activated already, here or elsewhere, or on its way: the card shows what it is now
      if (e instanceof BackendError && STALE.has(e.code ?? "")) await refresh();
    } finally {
      setBusy(false);
    }
  };
  const review = () =>
    run(async () => {
      if (!chosen || !amount) return;
      setFrom(chosen.id);
      setQuote(await api.pqActivationQuote(account.id, chosen.address, amount));
    });
  const activate = () =>
    run(async () => {
      if (!quote || !payer || short) return;
      // Its fee reserve unfunded is kept with the account (PQAccount.reserveUnfunded): the card reads it
      // again at once, not at the next block (onActivated)
      try {
        await api.pqActivateFrom(account.id, quote.from, quote.valueWei, quote.totalWei);
      } catch (e) {
        // Dearer than reviewed: the review shows the new price beside the error
        if (e instanceof BackendError && e.code === "pq.err.priceChanged")
          setQuote(await api.pqActivationQuote(account.id, quote.from, quote.valueWei));
        throw e;
      }
      // Activating now: the card says so, and whether its fee reserve was funded
      await refresh();
      onActivated?.();
    });

  // Reviewing: what the paying account pays, and Activate
  const reviewing =
    quote && payer ? (
      <div className="flex flex-col gap-4 pt-1">
        <span className="text-sm font-medium text-muted-foreground">{t("wallet.send.review")}</span>
        <Rows as="dl">
          <Property label={t("wallet.send.from")}>
            <AddressAvatar address={payer.address} size={20} />
            <span className="truncate">{label(payer)}</span>
          </Property>
          <Property label={t("pq.activate.movesIn")}>{lax(quote.valueWei)} LAX</Property>
          <Property label={t("wallet.review.fee")}>{lax(quote.feeWei)} LAX</Property>
          {quote.reserveWei !== "0" && (
            <Property label={t("pq.review.reserve")}>
              {t("pq.review.reserveValue", { amount: lax(quote.reserveWei) })}
            </Property>
          )}
          <Property label={t("wallet.review.total")}>
            <span className="font-semibold text-foreground">{lax(quote.totalWei)} LAX</span>
          </Property>
        </Rows>
        {(!quote.sufficient || short) && <Notice tone="critical">{t("wallet.err.insufficient")}</Notice>}
        {error && <Notice tone="critical">{error}</Notice>}
        <div className="flex flex-wrap gap-3">
          <button
            type="button"
            className="btn btn-flat"
            onClick={() => {
              // What went wrong was the review's: the picker starts clean
              setQuote(null);
              setError(null);
            }}
            disabled={busy}
          >
            <ArrowLeft className="size-4" />
            {t("common.back")}
          </button>
          <button
            type="button"
            className="btn btn-primary min-w-40"
            onClick={activate}
            disabled={busy || !quote.sufficient || short}
            autoFocus
          >
            {busy && <Loader2 className="size-3.5 animate-spin" />}
            {busy ? t("wallet.review.signing") : t("pq.activate.cta")}
          </button>
        </div>
      </div>
    ) : null;

  // Choosing who pays, among those that hold all it takes
  const picking = (
    <div className="flex flex-col gap-4 pt-1">
      {needed !== null ? (
        <span className="text-sm font-medium text-muted-foreground">
          {t("pq.activate.pickDesc", { amount: about(needed) })}
        </span>
      ) : (
        // What it takes couldn't be read: why, and the way to read it again
        cost.error && (
          <Notice
            tone="critical"
            action={
              <button type="button" className="btn btn-tinted" onClick={cost.retry} disabled={cost.loading}>
                {cost.loading && <Loader2 className="size-3.5 animate-spin" />}
                {t("pq.create.retry")}
              </button>
            }
          >
            {cost.error}
          </Notice>
        )
      )}
      {needed !== null &&
        // No account here can pay one: the way to make one
        (payers.length === 0 ? (
          <MakePayer account={account} />
        ) : enough.length === 0 ? (
          <Notice tone="info">{t("pq.activate.noneEnough", { amount: about(needed) })}</Notice>
        ) : (
          <div className="flex flex-col divide-y divide-border overflow-hidden rounded-xl border border-border">
            {enough.map((a) => (
              <button
                key={a.id}
                type="button"
                onClick={() => setFrom(a.id)}
                aria-pressed={a.id === chosen?.id}
                className={`flex items-center gap-3.5 px-4 py-3 text-left transition-colors ${
                  a.id === chosen?.id ? "bg-selected/60" : "hover:bg-hover"
                }`}
              >
                <RadioMark selected={a.id === chosen?.id} />
                <AddressAvatar address={a.address} size={28} />
                <span className="min-w-0 flex-1 truncate">{label(a)}</span>
                <span className="shrink-0 text-sm text-muted-foreground tabular-nums">
                  <Balance wei={balances[a.id]} />
                </span>
              </button>
            ))}
          </div>
        ))}
      {error && <Notice tone="critical">{error}</Notice>}
      <div className="flex flex-wrap gap-3">
        <button type="button" className="btn btn-flat" onClick={onCancel} disabled={busy}>
          {t("common.cancel")}
        </button>
        <button type="button" className="btn btn-primary min-w-40" onClick={review} disabled={busy || !chosen}>
          {busy && <Loader2 className="size-3.5 animate-spin" />}
          {t("wallet.send.review")}
          {!busy && <ChevronRight className="size-4" />}
        </button>
      </div>
    </div>
  );

  // From one to the other as the app's flows go: a glide of the height, a cross-fade
  return <Swapping swap={reviewing ? "review" : "pick"}>{reviewing ?? picking}</Swapping>;
}
