import { useCallback, useEffect, useState } from "react";
import { Clock, Eye, Lock, OctagonAlert, ShieldCheck, TriangleAlert } from "lucide-react";
import { api, walletError, type PQAccount, type WalletAccount } from "../../lib/api";
import { formatInt, sameAddress } from "../../lib/format";
import { useNode } from "../../lib/live";
import { useStagger } from "../../lib/motion";
import { PAGE_WIDE } from "../../lib/layout";
import { accountLabel, useWallet } from "../../lib/wallet";
import { useT } from "../../i18n";
import { useSettingsSheet } from "../../lib/settingsSheet";
import { ActivitySpinner } from "../../components/ui/ActivitySpinner";
import { CardRow, CardRows } from "../../components/ui/CardRow";
import { GlowCard } from "../../components/ui/GlowCard";
import { NodeOffRow } from "./common";
import { RevealPhraseModal } from "./Phrase";
import { LockNow, MoveSteps, useMove } from "./Move";
import { useNow } from "../../lib/useNow";
import { useSummary } from "./common";
import { RecentActivity } from "./Activity";
import { PQPendingSection } from "./PendingQuantumSafe";
import { AccountHead, BalanceFigure, CardActions, DamagedRow } from "./AccountCard";
import { useFinality } from "../../lib/finality";

const LAX_DECIMALS = 18;

/**
 * usePQAccount reads a quantum-safe account's state and balance, again
 * with each block (the backend's own engine follows activations
 * meanwhile) and after anything done to it here.
 */
export function usePQAccount(id: string) {
  const t = useT();
  const head = useNode()?.currentBlock ?? 0;
  const [account, setAccount] = useState<PQAccount | null>(null);
  const [error, setError] = useState<string | null>(null);
  const reload = useCallback(async () => {
    try {
      const list = await api.pqAccounts();
      setAccount(list.find((a) => a.id === id) ?? null);
      setError(null);
    } catch (e) {
      setError(walletError(e, t));
    }
  }, [id, t]);
  useEffect(() => {
    reload();
  }, [reload, head]);
  return { account, error, reload };
}

/**
 * QuantumSafeOverview is a quantum-safe account's Overview, as a standard
 * account's is laid out: the card with who it is, what it holds and the
 * two things to do with it, and across its foot what needs attention:
 * its activation, a restore's cancel, a move
 * into it. Its payments and activity follow.
 */
export function QuantumSafeOverview({ account }: { account: WalletAccount }) {
  const t = useT();
  const stagger = useStagger();
  const node = useNode();
  const { info } = useWallet();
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

  return (
    <div className={`flex flex-col gap-6 p-5 ${PAGE_WIDE}`}>
      <GlowCard {...stagger} aria-label={label}>
        <div className="relative flex flex-col gap-6">
          <AccountHead account={account} label={label} />

          <BalanceFigure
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
          />

          {/* Watch-only, its keys changed elsewhere, it sends nothing from here; before its activation it can't yet */}
          <CardActions account={account} />

          <CardRows>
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
            <MoveRow account={account} />
            {pq && <StateRows pq={pq} onChanged={reload} />}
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
          </CardRows>
        </div>
      </GlowCard>

      {/* What waits, then its newest activity, as a standard account's */}
      <PQPendingSection account={account} now={now} />
      <RecentActivity view={view} running={viewRunning} now={now} />

      <RevealPhraseModal open={reveal} onClose={() => setReveal(false)} seedId={account.seedId || null} />
    </div>
  );
}

/**
 * StateRows are the rows a quantum-safe account's state gives its card:
 * what activates it, that it's activating, a restored account's cancel
 * before it sends, and keys changed elsewhere.
 */
function StateRows({ pq, onChanged }: { pq: PQAccount; onChanged: () => void }) {
  const t = useT();
  const { time } = useFinality();
  const { openAt } = useSettingsSheet();

  return (
    <>
      {pq.state === "watch" && (
        <CardRow tone="warn" icon={Eye} title={t("pq.state.watch")} desc={t("pq.restore.watchNote")} />
      )}
      {pq.state === "created" && (
        // Not activated: a payment from one of the wallet's standard accounts does it, in its own flow
        <CardRow
          tone="info"
          icon={ShieldCheck}
          title={t("pq.state.created")}
          desc={t("pq.create.readyDesc", { time })}
          action={
            <button
              type="button"
              className="btn btn-tinted shrink-0"
              onClick={() => openAt("accounts", { kind: "accounts.activatePQ", id: pq.id })}
            >
              {t("pq.receive.payActivation")}
            </button>
          }
        />
      )}
      {pq.state === "deploying" && (
        <CardRow tone="info" icon={Clock} title={t("pq.state.deploying")} desc={t("pq.receive.activating", { time })} />
      )}
      {pq.restore === "cancel" && <CancelPendingRow pq={pq} onChanged={onChanged} />}
      {pq.restore === "waiting" && <CardRow tone="info" icon={Clock} desc={t("pq.restore.waitingBody", { time })} />}
    </>
  );
}

/**
 * CancelPendingRow is on a restored account until it can send: anything
 * another computer signed may still be waiting, so it's cancelled first,
 * and new payments wait until that cancel is final (PQ-ACCOUNT-SPEC.md
 * §6.3).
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

/**
 * MoveRow is a move of standard accounts' LAX into a quantum-safe account
 * (implementation plan §4.4), on the card of the account it moves into
 * and of each it moves from: its steps, and while it runs, that the
 * wallet stays unlocked, with Lock now. It survives restarts: the move is
 * the backend's.
 */
export function MoveRow({ account }: { account: WalletAccount }) {
  const t = useT();
  const move = useMove();
  if (!move || move.stage === "done") return null;
  const mine = move.into === account.id || move.sources.some((s) => sameAddress(s.address, account.address));
  if (!mine) return null;
  return (
    <CardRow
      tone="info"
      icon={ShieldCheck}
      title={t("pq.move.title")}
      desc={
        <span className="flex flex-col gap-2">
          {/* Named for the move, not "Progress": the upgrade flow's own list may be open over this card */}
          <MoveSteps move={move} label={t("pq.move.title")} inline />
          <span>{t("pq.move.staysUnlocked")}</span>
        </span>
      }
      action={<LockNow />}
    />
  );
}
