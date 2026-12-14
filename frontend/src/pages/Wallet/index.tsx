import { useState } from "react";
import { useNavigate } from "react-router-dom";
import { Clock, OctagonAlert, ShieldAlert, ShieldCheck, TriangleAlert } from "lucide-react";
import { api, walletError, type WalletAccount } from "../../lib/api";
import { formatInt, formatLax, sameAddress } from "../../lib/format";
import { useNow } from "../../lib/useNow";
import { useStagger } from "../../lib/motion";
import { accountLabel, useWallet } from "../../lib/wallet";
import { useT } from "../../i18n";
import { Pill } from "../../components/ui/Pill";
import { CardRow, CardRows } from "../../components/ui/CardRow";
import { Tooltip } from "../../components/ui/Tooltip";
import { BackupModal } from "./AccountForms";
import { NodeOffRow, useSummary } from "./common";
import { GlowCard } from "../../components/ui/GlowCard";
import { PAGE_WIDE } from "../../lib/layout";
import { RevealPhraseModal } from "./Phrase";
import { PendingRequests } from "../Offline/Requests";
import { PendingSection, RecentActivity } from "./Activity";
import { MoveRow, QuantumSafeOverview } from "./QuantumSafeOverview";
import { AccountHead, BalanceFigure, CardActions, DamagedRow } from "./AccountCard";

/**
 * WalletPage is the app's home: the selected account's balance, the way
 * to send and receive, and its activity, all read from the local node.
 * With no account yet the window is EmptyWallet's instead.
 */
export default function WalletPage() {
  const wallet = useWallet();
  if (!wallet.info) return null;
  // A wallet without its password is the greeting's (Hello), shown in the app's place
  if (!wallet.info.hasPassword) return null;
  // With no account the window is EmptyWallet's (App's Shell), not a page's
  return wallet.account ? <Overview /> : null;
}

/** How long "No rush" stays dismissed, per account (implementation plan §4.2). */
const NUDGE_DISMISS_MS = 30 * 24 * 60 * 60 * 1000;
const nudgeKey = (address: string) => `pq.nudge.${address.toLowerCase()}`;

/**
 * QuantumRow is the account card's row about quantum safety (implementation
 * plan §4.2): an account that has sent, so its key is public, is asked to
 * upgrade; one that never has is told there's no rush, which it can put
 * away for 30 days. A retired account says where its LAX went, and offers
 * to move what reached it since.
 */
function QuantumRow({
  account,
  balanceWei,
  exposed,
}: {
  account: WalletAccount;
  balanceWei: string;
  exposed: boolean;
}) {
  const t = useT();
  const navigate = useNavigate();
  const [dismissed, setDismissed] = useState(() => {
    const at = Number(localStorage.getItem(nudgeKey(account.address)) ?? 0);
    return Date.now() - at < NUDGE_DISMISS_MS;
  });
  const [moving, setMoving] = useState(false);
  const [error, setError] = useState<string | null>(null);
  if (account.watchOnly || account.hardware || balanceWei === "") return null;
  const balance = BigInt(balanceWei);
  if (account.retiredInto) {
    if (balance === 0n) return null;
    return (
      <CardRow
        tone="info"
        icon={ShieldCheck}
        title={t("pq.retired.arrived", { amount: `${formatLax(balanceWei, 6)} LAX` })}
        desc={error ?? t("pq.retired.arrivedDesc")}
        action={
          <button
            type="button"
            className="btn btn-tinted"
            disabled={moving}
            onClick={async () => {
              setMoving(true);
              setError(null);
              try {
                await api.pqMoveRetired(account.address);
              } catch (e) {
                setError(walletError(e, t));
              } finally {
                setMoving(false);
              }
            }}
          >
            {t("pq.retired.move")}
          </button>
        }
      />
    );
  }
  if (balance === 0n) return null;
  if (exposed) {
    return (
      <CardRow
        tone="warn"
        icon={ShieldAlert}
        title={t("pq.nudge.exposed")}
        desc={t("pq.nudge.exposedDesc")}
        label={t("pq.nudge.exposed")}
        onClick={() => navigate("/accounts/upgrade")}
      />
    );
  }
  if (dismissed) return null;
  return (
    <CardRow
      tone="info"
      icon={ShieldCheck}
      title={t("pq.nudge.unexposed")}
      desc={t("pq.nudge.unexposedDesc")}
      action={
        <span className="flex gap-2">
          <button
            type="button"
            className="btn btn-flat"
            onClick={() => {
              localStorage.setItem(nudgeKey(account.address), String(Date.now()));
              setDismissed(true);
            }}
          >
            {t("pq.nudge.later")}
          </button>
          <button type="button" className="btn btn-tinted" onClick={() => navigate("/accounts/upgrade")}>
            {t("pq.nudge.upgrade")}
          </button>
        </span>
      }
    />
  );
}

/** Overview is the selected account's page: a standard account's, or a quantum-safe one's. */
function Overview() {
  const { account } = useWallet();
  if (!account) return null;
  return account.kind === "pq" ? <QuantumSafeOverview account={account} /> : <StandardOverview />;
}

function StandardOverview() {
  const t = useT();
  const stagger = useStagger();
  const now = useNow(5000);
  const { info, account } = useWallet();
  const { view, err, running, refresh } = useSummary(account?.address);
  const [backup, setBackup] = useState(false);
  const [reveal, setReveal] = useState(false);
  if (!account || !info) return null;
  const label = accountLabel(account, info.accounts, t);
  const balanceKnown = !!view?.balanceWei;
  const damaged = info.damaged ?? [];
  const outgoing = view?.pending.filter((tx) => sameAddress(tx.from, view.address)).length ?? 0;

  return (
    <div className={`flex flex-col gap-6 p-5 ${PAGE_WIDE}`}>
      {/* The account's card: who it is, what it holds, and the two things to do with it */}
      <GlowCard {...stagger} aria-label={label}>
        <div className="relative flex flex-col gap-6">
          <AccountHead
            account={account}
            label={label}
            aside={
              view &&
              view.pending.length > 0 && (
                <Tooltip content={outgoing > 0 ? t("wallet.waitingOut", { n: outgoing }) : t("wallet.waitingDesc")}>
                  <Pill tone="info" className="h-7 gap-1.5 px-3 text-sm tabular-nums">
                    <Clock className="size-3.5" />
                    {t("wallet.waiting")} · {formatInt(view.pending.length)}
                  </Pill>
                </Tooltip>
              )
            }
          />

          <BalanceFigure
            balanceWei={balanceKnown ? view!.balanceWei : undefined}
            status={
              !running
                ? t("wallet.balanceOffline")
                : !view
                  ? "…"
                  : balanceKnown
                    ? t("wallet.balanceAt", { block: formatInt(view.headBlock) })
                    : t("wallet.balanceSyncing")
            }
          />

          <CardActions account={account} />

          {/* What needs attention, the wallet first, then the node and the balance read from it, then the account: rows across the card's foot, under a hairline each */}
          <CardRows>
            {damaged.length > 0 && <DamagedRow damaged={damaged} />}
            {!running && <NodeOffRow />}
            {err && (
              <CardRow
                tone="critical"
                icon={OctagonAlert}
                title={t("wallet.balanceErr.title")}
                desc={t("wallet.balanceErr.desc")}
                detail={err}
              />
            )}
            <MoveRow account={account} />
            <QuantumRow
              account={account}
              balanceWei={view?.balanceWei ?? ""}
              exposed={(view?.nonce ?? 0) > 0 || outgoing > 0 || !!account.signedMessage}
            />
            {!account.backedUp &&
              (account.fromSeed ? (
                <CardRow
                  tone="warn"
                  icon={TriangleAlert}
                  title={t("wallet.phrase.missingTitle")}
                  desc={t("wallet.phrase.missingDesc")}
                  label={`${t("wallet.phrase.missingTitle")}. ${t("wallet.phrase.showConfirm")}`}
                  onClick={() => setReveal(true)}
                />
              ) : (
                <CardRow
                  tone="warn"
                  icon={TriangleAlert}
                  title={t("wallet.backup.missingTitle")}
                  desc={t("wallet.backup.missingDesc")}
                  label={`${t("wallet.backup.missingTitle")}. ${t("wallet.backup.cta")}`}
                  onClick={() => setBackup(true)}
                />
              ))}
          </CardRows>
        </div>
      </GlowCard>

      <PendingRequests />

      <PendingSection view={view} refresh={refresh} now={now} />
      <RecentActivity view={view} running={running} now={now} />

      <RevealPhraseModal open={reveal} onClose={() => setReveal(false)} seedId={account.seedId || null} />
      <BackupModal open={backup} onClose={() => setBackup(false)} account={account} label={label} />
    </div>
  );
}
