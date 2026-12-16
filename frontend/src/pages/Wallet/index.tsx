import { useEffect, useState } from "react";
import { useNavigate, useSearchParams } from "react-router-dom";
import { Clock, OctagonAlert, ShieldAlert, ShieldCheck, TriangleAlert } from "lucide-react";
import { api, walletError, type WalletAccount } from "../../lib/api";
import { formatInt, formatLax, sameAddress } from "../../lib/format";
import { useNow } from "../../lib/useNow";
import { useStagger } from "../../lib/motion";
import { accountLabel, canReceive, usePQAvailable, useWallet } from "../../lib/wallet";
import { useSettingsSheet } from "../../lib/settingsSheet";
import { useT } from "../../i18n";
import { Pill } from "../../components/ui/Pill";
import { Banners, CardRow } from "../../components/ui/CardRow";
import { Tooltip } from "../../components/ui/Tooltip";
import { BackupModal } from "./AccountForms";
import { NodeOffRow, useSummary } from "./common";
import { GlowCard } from "../../components/ui/GlowCard";
import { PAGE_WIDE } from "../../lib/layout";
import { RevealPhraseModal } from "./Phrase";
import { PendingRequests } from "../Offline/Requests";
import { PendingSection, RecentActivity } from "./Activity";
import { QuantumSafeOverview } from "./QuantumSafeOverview";
import { AccountHead, CardActions, DamagedRow } from "./AccountCard";
import { notActivated, useOpenActivation } from "./Activation";
import { OverviewCards, PayRequestsBanner, TrendedBalance } from "./OverviewParts";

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

/** How long the row about quantum safety stays put away, per account. */
const NUDGE_DISMISS_MS = 30 * 24 * 60 * 60 * 1000;
const nudgeKey = (address: string) => `pq.nudge.${address.toLowerCase()}`;

/**
 * QuantumRow is the account card's row about quantum safety. An account
 * whose key is public, because it has sent or signed a message (each said as it is), is asked to move its funds to a
 * Virtual SPHINCS+ account: to one that can receive them already, by Send;
 * to activating one not activated yet; else to making one. One that never
 * has is told there's no rush. Either can be put away for 30 days, and
 * neither shows for an account holding no more than it costs to move, nor
 * on a network where no quantum-safe account can be made.
 */
function QuantumRow({
  account,
  balanceWei,
  sent,
  signed,
}: {
  account: WalletAccount;
  balanceWei: string;
  /** It has sent a transaction: its key is public. */
  sent: boolean;
  /** It has signed a message here: its key is public. */
  signed: boolean;
}) {
  const t = useT();
  const { info, select } = useWallet();
  const available = usePQAvailable();
  const { openAt } = useSettingsSheet();
  const navigate = useNavigate();
  const openActivation = useOpenActivation();
  const exposed = sent || signed;
  const [dismissed, setDismissed] = useState(() => {
    const at = Number(localStorage.getItem(nudgeKey(account.address)) ?? 0);
    return Date.now() - at < NUDGE_DISMISS_MS;
  });
  // What one plain transfer from it costs: below that, there's nothing to move
  const [fee, setFee] = useState<bigint | null>(null);
  const holds = balanceWei !== "" && BigInt(balanceWei) > 0n;
  useEffect(() => {
    if (!holds || account.watchOnly || account.hardware || !available) return;
    let alive = true;
    api.walletQuote(account.address, account.address, "0", "").then(
      (q) => alive && setFee(BigInt(q.feeWei)),
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [account.address, account.watchOnly, account.hardware, holds, available]);
  if (!available || account.watchOnly || account.hardware || !holds || dismissed) return null;
  if (fee !== null && BigInt(balanceWei) <= fee) return null;

  const later = (
    <button
      type="button"
      className="btn btn-flat shrink-0"
      onClick={() => {
        localStorage.setItem(nudgeKey(account.address), String(Date.now()));
        setDismissed(true);
      }}
    >
      {t("pq.nudge.later")}
    </button>
  );
  if (!exposed) {
    return (
      <CardRow
        tone="info"
        icon={ShieldCheck}
        title={t("pq.nudge.unexposed")}
        desc={t("pq.nudge.unexposedDesc")}
        action={later}
      />
    );
  }

  // Where the funds go: a Virtual SPHINCS+ account that takes them now, one to activate, or a new one
  const pqs = (info?.accounts ?? []).filter((a) => a.kind === "pq" && !a.watchOnly);
  const ready = pqs.find((a) => canReceive(a) && a.pq?.state === "deployed");
  const dormant = pqs.find(notActivated);
  const move = () => {
    if (ready) navigate(`/send?to=${ready.address}`);
    else if (dormant) {
      select(dormant.id).then(() => openActivation(dormant.id));
    } else openAt("accounts", { kind: "accounts.createPQ" });
  };
  return (
    <CardRow
      tone="warn"
      icon={ShieldAlert}
      title={t("pq.nudge.exposed")}
      desc={sent ? t("pq.nudge.exposedDesc") : t("pq.nudge.exposedSignedDesc")}
      action={
        <span className="flex shrink-0 flex-wrap justify-end gap-2">
          {later}
          <button type="button" className="btn btn-tinted shrink-0" onClick={move}>
            {t("pq.nudge.move")}
          </button>
        </span>
      }
    />
  );
}

/**
 * Overview is the selected account's page: a standard account's, or a
 * quantum-safe one's. A link for another of the wallet's accounts (a
 * notification's, ?account= its ID or address) shows that one.
 */
function Overview() {
  const { info, account, select } = useWallet();
  const [params, setParams] = useSearchParams();
  const wanted = params.get("account");
  useEffect(() => {
    if (!wanted) return;
    const a = info?.accounts.find((x) => x.id === wanted || sameAddress(x.address, wanted));
    if (a && a.id !== account?.id) select(a.id).catch(() => {});
    setParams({}, { replace: true });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [wanted]);
  if (!account) return null;
  // Another quantum-safe account's starts from nothing: what was read, opened or asked of one isn't carried to the next
  return account.kind === "pq" ? <QuantumSafeOverview key={account.id} account={account} /> : <StandardOverview />;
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
      <GlowCard {...stagger} aria-label={label} wash>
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

          <TrendedBalance
            address={account.address}
            head={view?.headBlock ?? 0}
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
        </div>
      </GlowCard>

      {/* What needs attention, the wallet first, then the node and the balance read from it, then what's asked of it, then the account: a banner each, under the card */}
      <Banners>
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
        <PayRequestsBanner />
        <QuantumRow
          // Its "No rush" put away is the account's own, read again for each
          key={account.id}
          account={account}
          balanceWei={view?.balanceWei ?? ""}
          sent={(view?.nonce ?? 0) > 0 || outgoing > 0}
          signed={!!account.signedMessage}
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
      </Banners>

      <OverviewCards account={account} view={view} />

      <PendingRequests />

      <PendingSection view={view} refresh={refresh} now={now} />
      <RecentActivity view={view} running={running} now={now} />

      <RevealPhraseModal open={reveal} onClose={() => setReveal(false)} seedId={account.seedId || null} />
      <BackupModal open={backup} onClose={() => setBackup(false)} account={account} label={label} />
    </div>
  );
}
