import { useEffect, useState } from "react";
import { AnimatePresence, motion } from "motion/react";
import { ArrowLeft, ChevronRight, Loader2, ShieldCheck } from "lucide-react";
import { useLocation, useNavigate } from "react-router-dom";
import { api, walletError, type PQActivationQuote, type WalletAccount } from "../../lib/api";
import { formatLax } from "../../lib/format";
import { SPRING, STAGGER } from "../../lib/motion";
import { accountLabel, useBalances, useWallet } from "../../lib/wallet";
import { useT } from "../../i18n";
import { useSettingsSheet } from "../../lib/settingsSheet";
import { Meter, Notice } from "../../components/ui/bits";
import { Swapping } from "../../components/ui/Swapping";
import { Property, Rows } from "../../components/ui/Panel";
import { RadioMark } from "../../components/ui/Choice";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { Balance } from "../../components/ui/AccountParts";
import { useFinality } from "../../lib/finality";

/** lax is an amount as a review shows it: to the millionth of a LAX. */
const lax = (wei: string) => formatLax(wei, 6);
/** about is what it takes, rounded up to the ten-thousandth: never less than it is. */
const about = (wei: bigint) => {
  const step = 10n ** 14n;
  return formatLax((((wei + step - 1n) / step) * step).toString(), 4);
};

/** canPay reports whether an account can pay an activation: a standard one whose key is here. */
const canPay = (a: WalletAccount) => a.kind === "standard" && !a.watchOnly && !a.hardware;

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

/** ActivationCost is what activating takes: the amount it's suggested to bring in, and that with the fee and fee reserve. */
type ActivationCost = { amount: string | null; needed: bigint | null; error: string | null };

/**
 * useActivationCost reads what activating an account takes, once, priced
 * from one of the accounts that could pay: about the same from any.
 */
function useActivationCost(account: WalletAccount): ActivationCost {
  const t = useT();
  const { info } = useWallet();
  const [cost, setCost] = useState<ActivationCost>({ amount: null, needed: null, error: null });
  const first = (info?.accounts ?? []).find(canPay)?.address;
  const created = account.pq?.state === "created";
  useEffect(() => {
    if (!created) return;
    let alive = true;
    (async () => {
      try {
        const need = await api.pqActivationNeeded(account.id);
        const total = first ? (await api.pqActivationQuote(account.id, first, need)).totalWei : need;
        if (alive) setCost({ amount: need, needed: BigInt(total), error: null });
      } catch (e) {
        if (alive) setCost({ amount: null, needed: null, error: walletError(e, t) });
      }
    })();
    return () => {
      alive = false;
    };
  }, [account.id, created, first, t]);
  return cost;
}

/**
 * ActivationHero takes the place of a quantum-safe account's balance and
 * its Send and Receive until it's activated (PQ-ACCOUNT-SPEC.md §9.2):
 * what activating does, and "Activate account", which folds open in the
 * card to the activation itself; then, paid, that it's activating until
 * that's final.
 */
export function ActivationHero({ account }: { account: WalletAccount }) {
  const t = useT();
  const { time } = useFinality();
  const location = useLocation();
  const [open, setOpen] = useState(false);
  // Read as the card shows, before it's opened: the fold measures what it
  // opens to as it starts, so what's in it must be there by then, or it
  // stops short and jumps the rest as it ends
  const cost = useActivationCost(account);
  const balances = useBalances();
  const ready = cost.error !== null || (cost.needed !== null && Object.keys(balances).length > 0);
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
        <Meter slow label={t("pq.state.deploying")} />
      </motion.div>
    );
  }

  return (
    <motion.div variants={STAGGER.item} className="flex flex-col gap-4">
      <div className="flex flex-col gap-1.5">
        <span className="text-2xl font-semibold tracking-tight">{t("pq.activate.heroTitle")}</span>
        <p className="max-w-xl text-muted-foreground">{t("pq.activate.heroDesc")}</p>
      </div>
      {!open && (
        <div>
          <button type="button" className="btn btn-primary btn-lg min-w-40" onClick={() => setOpen(true)}>
            <ShieldCheck className="size-4" />
            {t("pq.activate.open")}
          </button>
        </div>
      )}
      {open && !ready && (
        <span className="flex items-center gap-2 text-sm text-muted-foreground">
          <Loader2 className="size-3.5 animate-spin" />
          {t("pq.activate.loading")}
        </span>
      )}
      <AnimatePresence initial={false}>
        {open && ready && (
          <motion.div
            key="activate"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={SPRING}
            className="overflow-hidden"
          >
            <ActivatePanel account={account} cost={cost} balances={balances} onCancel={() => setOpen(false)} />
          </motion.div>
        )}
      </AnimatePresence>
    </motion.div>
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
}: {
  account: WalletAccount;
  cost: ActivationCost;
  balances: Record<string, string>;
  onCancel: () => void;
}) {
  const t = useT();
  const { info, refresh } = useWallet();
  const { amount, needed } = cost;
  const [from, setFrom] = useState<string | null>(null);
  const [quote, setQuote] = useState<PQActivationQuote | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(cost.error);
  const payers = (info?.accounts ?? []).filter(canPay);

  const enough = needed === null ? [] : payers.filter((a) => balances[a.id] && BigInt(balances[a.id]) >= needed);
  const chosen = enough.find((a) => a.id === from) ?? enough[0] ?? null;
  const label = (a: WalletAccount) => (info ? accountLabel(a, info.accounts, t) : a.name);

  const run = async (f: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await f();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };
  const review = () =>
    run(async () => {
      if (!chosen || !amount) return;
      setQuote(await api.pqActivationQuote(account.id, chosen.address, amount));
    });
  const activate = () =>
    run(async () => {
      if (!chosen || !quote) return;
      await api.pqActivateFrom(account.id, chosen.address, quote.valueWei);
      // Activating now: the card says so
      await refresh();
    });

  // Reviewing: what the chosen account pays, and Activate
  const reviewing =
    quote && chosen ? (
      <div className="flex flex-col gap-4 pt-1">
        <span className="text-sm font-medium text-muted-foreground">{t("wallet.send.review")}</span>
        <Rows as="dl">
          <Property label={t("wallet.send.from")}>
            <AddressAvatar address={chosen.address} size={20} />
            <span className="truncate">{label(chosen)}</span>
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
        {!quote.sufficient && <Notice tone="critical">{t("wallet.err.insufficient")}</Notice>}
        {error && <Notice tone="critical">{error}</Notice>}
        <div className="flex flex-wrap gap-3">
          <button type="button" className="btn btn-flat" onClick={() => setQuote(null)} disabled={busy}>
            <ArrowLeft className="size-4" />
            {t("common.back")}
          </button>
          <button
            type="button"
            className="btn btn-primary min-w-40"
            onClick={activate}
            disabled={busy || !quote.sufficient}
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
      <span className="text-sm font-medium text-muted-foreground">
        {needed === null ? t("pq.activate.loading") : t("pq.activate.pickDesc", { amount: about(needed) })}
      </span>
      {needed !== null &&
        (enough.length === 0 ? (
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
