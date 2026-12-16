import { useEffect, useState } from "react";
import { Clock, Eye, Fuel, OctagonAlert, ShieldAlert, TriangleAlert } from "lucide-react";
import { useNavigate } from "react-router-dom";
import {
  api,
  onEvent,
  walletError,
  type BackgroundEvent,
  type PQAccount,
  type PQIntent,
  type WalletAccount,
} from "../../lib/api";
import { formatInt, formatLax, formatUnits, shortHex } from "../../lib/format";
import { useNode } from "../../lib/live";
import { useStagger } from "../../lib/motion";
import { PAGE_WIDE } from "../../lib/layout";
import { accountLabel, useWallet } from "../../lib/wallet";
import { useT } from "../../i18n";
import { useSettingsSheet } from "../../lib/settingsSheet";
import { ActivitySpinner } from "../../components/ui/ActivitySpinner";
import { Banners, CardRow } from "../../components/ui/CardRow";
import { GlowCard } from "../../components/ui/GlowCard";
import { NodeOffRow } from "./common";
import { RevealPhraseModal } from "./Phrase";
import { useNow } from "../../lib/useNow";
import { useSummary } from "./common";
import { RecentActivity } from "./Activity";
import { OverviewCards, PayRequestsBanner, TrendedBalance } from "./OverviewParts";
import { PQPendingSection } from "./PendingQuantumSafe";
import { AccountHead, CardActions, DamagedRow, FixedGasRow } from "./AccountCard";
import { ActivationHero, notActivated } from "./Activation";
import { useFinality } from "../../lib/finality";
import { useRelaysSet } from "../../lib/relays";
import { FundReserveModal } from "./FundReserve";
import { notMadeKey, putAwayNotMade, usePQAccount } from "../../lib/pqAccount";

/**
 * QuantumSafeOverview is a quantum-safe account's Overview, as a standard
 * account's is laid out: the card with who it is, what it holds and the
 * two things to do with it, and across its foot what needs attention: a
 * restore's cancel. Its payments and activity follow.
 * Until it's activated the card is dormant, unlit, and where its balance
 * and Send and Receive go it offers the activation (ActivationHero).
 */
export function QuantumSafeOverview({ account }: { account: WalletAccount }) {
  const t = useT();
  const stagger = useStagger();
  const node = useNode();
  const { info, refresh } = useWallet();
  const { account: pq, error, reload } = usePQAccount(account.id);
  const now = useNow(5000);
  // Its history, read by its address as any account's
  const { view, running: viewRunning } = useSummary(account.address);
  const [reveal, setReveal] = useState(false);
  if (!info) return null;
  const label = accountLabel(account, info.accounts, t);
  const running = !!node?.running;
  const total = pq?.balanceWei ?? "";
  const damaged = info.damaged ?? [];
  const dormant = notActivated(account);

  return (
    <div className={`flex flex-col gap-6 p-5 ${PAGE_WIDE}`}>
      <GlowCard {...stagger} aria-label={label} tone={dormant ? "dormant" : null} wash>
        <div className="relative flex flex-col gap-6">
          <AccountHead account={account} label={label} />

          {dormant ? (
            <ActivationHero
              account={account}
              balanceWei={pq?.balanceWei}
              reserveUnfunded={pq?.reserveUnfunded}
              reserveFunding={pq?.reserveFunding}
              reserveCancelling={pq?.reserveCancelling}
              reserveHeld={pq?.reserveHeld}
              onChanged={reload}
            />
          ) : (
            <>
              <TrendedBalance
                address={account.address}
                head={node?.currentBlock ?? 0}
                balanceWei={total || undefined}
                status={
                  !running
                    ? t("wallet.balanceOffline")
                    : !pq
                      ? "…"
                      : total
                        ? t("wallet.balanceAt", { block: formatInt(node?.currentBlock ?? 0) })
                        : t("wallet.balanceSyncing")
                }
                note={pq && <FeeReserveNote pq={pq} />}
              />
              {/* Watch-only, its keys changed elsewhere, it sends nothing from here */}
              <CardActions account={account} />
            </>
          )}
        </div>
      </GlowCard>

      {/* What needs attention: a banner each, under the card */}
      <Banners>
        {damaged.length > 0 && <DamagedRow damaged={damaged} />}
        {!running && <NodeOffRow />}
        {error && (
          <CardRow
            tone="critical"
            icon={OctagonAlert}
            title={t("wallet.balanceErr.title")}
            desc={t("wallet.balanceErr.desc")}
            detail={error}
          />
        )}
        {/* The account list too: whether it can send follows its restore's cancel */}
        {pq && (
          <StateRows
            pq={pq}
            onChanged={() => {
              reload();
              refresh();
            }}
          />
        )}
        {pq?.state === "deployed" && <NotMadeRows account={account} />}
        {/* Its address shows from the start: who can't pay it, before it's given out */}
        {dormant && <FixedGasRow />}
        {!account.backedUp && (
          <CardRow
            tone="warn"
            icon={TriangleAlert}
            title={t("wallet.phrase.missingTitle")}
            desc={t("wallet.phrase.missingDesc")}
            label={`${t("wallet.phrase.missingTitle")}. ${t("wallet.phrase.showConfirm")}`}
            onClick={() => setReveal(true)}
          />
        )}
        {!dormant && <PayRequestsBanner />}
      </Banners>

      {!dormant && <OverviewCards account={account} view={view} />}

      {/* What waits, then its newest activity, as a standard account's */}
      <PQPendingSection account={account} now={now} />
      <RecentActivity view={view} running={viewRunning} now={now} />

      <RevealPhraseModal open={reveal} onClose={() => setReveal(false)} seedId={account.seedId || null} />
    </div>
  );
}

/**
 * FeeReserveNote is what a quantum-safe account's fee reserve holds, under
 * its balance and apart from it (docs/virtual-sphincsplus-spec.md §12.1): a standard
 * key's address that pays its network fees, so outside its quantum-safe
 * keys (funding it, when it can't pay a payment, is the card's ReserveRow).
 * Nothing while the node can't tell, or for an account not activated.
 */
function FeeReserveNote({ pq }: { pq: PQAccount }) {
  const t = useT();
  if (pq.state !== "deployed" || pq.feeReserveWei === "") return null;
  return BigInt(pq.feeReserveWei) === 0n
    ? t("pq.overview.feeReserveEmpty")
    : t("pq.overview.feeReserve", { amount: formatLax(pq.feeReserveWei, 6) });
}

/**
 * NotMadeRows are the card's rows for payments signed here that weren't
 * made and never will be (docs/virtual-sphincsplus-spec.md §15): one an intent not
 * signed here took the place of, in a block; one whose transaction failed
 * past its deadline (sent again, at its nonce); one that expired before it
 * went out; and one that another version of the payment at its nonce,
 * the one that went, didn't carry. The wallet doesn't send them again on
 * its own. Each says so, to whom and how much, with Send again
 * (prefilled; sent again, it's put away) and Done to put it away. Read
 * again with each block, and when the accounts' engine tells of one of
 * this account's payments not made: it finds them on its own round, not
 * with a block, and the notification of one links here.
 */
function NotMadeRows({ account }: { account: WalletAccount }) {
  const t = useT();
  const navigate = useNavigate();
  const head = useNode()?.currentBlock ?? 0;
  const [intents, setIntents] = useState<PQIntent[]>([]);
  const [, setPut] = useState(0);
  const [told, setTold] = useState(0);
  useEffect(
    () =>
      onEvent<BackgroundEvent>("pq-background", (e) => {
        if (e?.kind === "paymentNotMade" && e.account === account.id) setTold((n) => n + 1);
      }),
    [account.id],
  );
  useEffect(() => {
    let alive = true;
    api.pqIntents(account.id).then(
      (r) =>
        alive &&
        setIntents(
          r.intents.filter(
            (p) => (p.foreign && !p.cancel && p.calls.length > 0) || (!p.foreign && (p.notMade?.length ?? 0) > 0),
          ),
        ),
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [account.id, head, told]);
  // Each payment by itself: Done puts that one away
  const rows = intents.flatMap((p) =>
    (p.foreign ? p.calls : (p.notMade ?? [])).map((c, i) => ({ p, c, key: notMadeKey(account.id, p, c, i) })),
  );
  const shown = rows.filter((r) => !localStorage.getItem(r.key));
  const done = (key: string) => {
    putAwayNotMade(key);
    setPut((n) => n + 1);
  };
  return (
    <>
      {shown.map(({ p, c, key }) => {
        const to = shortHex(c.to, 6, 4);
        return (
          <CardRow
            key={key}
            tone="warn"
            icon={TriangleAlert}
            title={t("pq.foreign.title", { amount: formatLax(c.valueWei, 6) })}
            desc={
              p.foreign
                ? t("pq.foreign.desc", { to })
                : p.state === "failed"
                  ? t("pq.notMade.failed", { to })
                  : p.state === "expired"
                    ? t("pq.notMade.expired", { to })
                    : t("pq.notMade.replaced", { to })
            }
            action={
              <span className="flex shrink-0 flex-wrap justify-end gap-2">
                <button type="button" className="btn btn-flat shrink-0" onClick={() => done(key)}>
                  {t("common.done")}
                </button>
                <button
                  type="button"
                  className="btn btn-tinted shrink-0"
                  // Put away once it's sent again from there, not before: the Send page does it
                  onClick={() =>
                    navigate(
                      `/send?${new URLSearchParams({ to: c.to, amount: formatUnits(c.valueWei, 18), notMade: key })}`,
                    )
                  }
                >
                  {t("pq.foreign.again")}
                </button>
              </span>
            }
          />
        );
      })}
    </>
  );
}

/**
 * StateRows are the rows a quantum-safe account's state gives its card:
 * a restored account's cancel before it sends, keys changed elsewhere,
 * a fee reserve not trusted any more, and one to fund. Its activation is the card's
 * own (ActivationHero).
 */
function StateRows({ pq, onChanged }: { pq: PQAccount; onChanged: () => void }) {
  const t = useT();
  const { time } = useFinality();

  return (
    <>
      {pq.state === "watch" && (
        <CardRow tone="warn" icon={Eye} title={t("pq.state.watch")} desc={t("pq.restore.watchNote")} />
      )}
      {pq.drained && <DrainedRow pq={pq} onChanged={onChanged} />}
      {pq.state === "deployed" && !pq.drained && (pq.reserveUnfunded || pq.feeReserveLow) && (
        <ReserveRow pq={pq} onChanged={onChanged} />
      )}
      {pq.restore === "cancel" && <CancelPendingRow pq={pq} onChanged={onChanged} />}
      {pq.restore === "waiting" && <CardRow tone="info" icon={Clock} desc={t("pq.restore.waitingBody", { time })} />}
    </>
  );
}

/**
 * DrainedRow is on an account whose fee reserve's key sent what the wallet
 * can't account for (docs/virtual-sphincsplus-spec.md §12.1): why, by its cause, and
 * that until it's trusted again the reserve isn't used or topped up and
 * its payments go through relay services; with the way to trust it again
 * (another computer with the phrase explains it).
 */
function DrainedRow({ pq, onChanged }: { pq: PQAccount; onChanged: () => void }) {
  const t = useT();
  const relays = useRelaysSet();
  const { openAt } = useSettingsSheet();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  return (
    <CardRow
      tone="warn"
      icon={ShieldAlert}
      title={t("pq.drain.title")}
      desc={`${t(pq.drainReason === "takenOver" ? "pq.drain.takenOver" : "pq.drain.unexpected")} ${t(
        relays === false ? "pq.drain.noRelay" : "pq.drain.relayed",
      )}`}
      detail={error}
      action={
        <span className="flex shrink-0 flex-wrap justify-end gap-2">
          {/* With none set up, payments can't go until the reserve is trusted, or one is added */}
          {relays === false && (
            <button type="button" className="btn btn-flat shrink-0" onClick={() => openAt("general")}>
              {t("pq.relays.title")}
            </button>
          )}
          <button
            type="button"
            className="btn btn-tinted shrink-0"
            disabled={busy}
            onClick={async () => {
              setBusy(true);
              setError(null);
              try {
                await api.pqTrustFeeReserve(pq.id);
                onChanged();
              } catch (e) {
                setError(walletError(e, t));
              } finally {
                setBusy(false);
              }
            }}
          >
            {busy && <ActivitySpinner size={14} />}
            {t("pq.drain.trust")}
          </button>
        </span>
      }
    />
  );
}

/**
 * ReserveRow is on an active account whose fee reserve wasn't funded with
 * its activation, or holds less than one payment's most fee
 * (docs/virtual-sphincsplus-spec.md §16.4): with no relay service set up it can't send
 * until the reserve is funded; with one, its payments go through relay
 * services, at their fee, meanwhile. Fund fee reserve pays it from a
 * standard account; once a transfer to it is on its way
 * (PQAccount.reserveFunding), the row says so until it's in a block,
 * with nothing more to do. Once that transfer is cancelled
 * (PQAccount.reserveCancelling), it isn't on its way, but can't be
 * funded again until the cancel is final: the row says so, and how
 * payments go meanwhile, with the way to add a relay service when none is.
 * A transfer held behind a gap in its payer's transactions
 * (PQAccount.reserveHeld) is shown the same way, until it has gone
 * through or is gone.
 */
function ReserveRow({ pq, onChanged }: { pq: PQAccount; onChanged: () => void }) {
  const t = useT();
  const relays = useRelaysSet();
  const { openAt } = useSettingsSheet();
  const [funding, setFunding] = useState(false);
  const blocked = relays === false;
  if (pq.reserveFunding && (pq.reserveCancelling || pq.reserveHeld)) {
    const held = !!pq.reserveHeld;
    return (
      <CardRow
        tone={blocked ? "warn" : "info"}
        icon={Fuel}
        title={t(held ? "pq.fund.heldTitle" : "pq.fund.cancelledTitle")}
        desc={`${t(held ? "pq.fund.heldAgain" : "pq.fund.cancelledAgain")} ${t(blocked ? "pq.fund.cancelledNoRelay" : "pq.fund.relayedDesc")}`}
        action={
          blocked && (
            <button type="button" className="btn btn-tinted shrink-0" onClick={() => openAt("general")}>
              {t("pq.relays.title")}
            </button>
          )
        }
      />
    );
  }
  if (pq.reserveFunding) {
    return <CardRow tone="info" icon={Clock} title={t("pq.fund.comingTitle")} desc={t("pq.fund.comingDesc")} />;
  }
  return (
    <>
      <CardRow
        tone={blocked ? "warn" : "info"}
        icon={Fuel}
        title={t(pq.reserveUnfunded ? "pq.fund.unfundedTitle" : "pq.fund.lowTitle")}
        desc={t(blocked ? "pq.fund.noRelayDesc" : "pq.fund.relayedDesc")}
        action={
          <button type="button" className="btn btn-tinted shrink-0" onClick={() => setFunding(true)}>
            {t("pq.fund.open")}
          </button>
        }
      />
      <FundReserveModal
        id={pq.id}
        open={funding}
        onClose={() => setFunding(false)}
        onDone={() => {
          setFunding(false);
          onChanged();
        }}
      />
    </>
  );
}

/**
 * CancelPendingRow is on a restored account until it can send: anything
 * another computer signed may still be waiting, so it's cancelled first,
 * and new payments wait until that cancel is final (docs/virtual-sphincsplus-spec.md
 * §18).
 */
function CancelPendingRow({ pq, onChanged }: { pq: PQAccount; onChanged: () => void }) {
  const t = useT();
  const { time } = useFinality();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  return (
    <CardRow
      tone="warn"
      icon={TriangleAlert}
      title={t("pq.restore.cancelTitle")}
      desc={t("pq.restore.cancelBody", { time })}
      detail={error}
      action={
        <button
          type="button"
          className="btn btn-tinted shrink-0"
          disabled={busy}
          onClick={async () => {
            setBusy(true);
            setError(null);
            try {
              await api.pqCancelPending(pq.id);
              onChanged();
            } catch (e) {
              setError(walletError(e, t));
            } finally {
              setBusy(false);
            }
          }}
        >
          {busy && <ActivitySpinner size={14} />}
          {t("pq.restore.cancelCta")}
        </button>
      }
    />
  );
}
