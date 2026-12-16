import { useEffect, useMemo, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { AnimatePresence, motion } from "motion/react";
import { Check, Copy, HandCoins, Inbox, Loader2, OctagonAlert, ShieldCheck, Usb } from "lucide-react";
import { api, walletError, type InboxStatus, type WalletAccount } from "../../lib/api";
import { DEVICE_NAME } from "../../components/hardware/Device";
import { accountLabel, canReceive, useWallet } from "../../lib/wallet";
import { useOfflineMode } from "../../lib/offline";
import { useNow } from "../../lib/useNow";
import { useT } from "../../i18n";
import { Notice } from "../../components/ui/bits";
import { useSummary } from "./common";
import { GlowCard } from "../../components/ui/GlowCard";
import { PAGE_WIDE } from "../../lib/layout";
import { useStagger } from "../../lib/motion";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { QRCode } from "../../components/ui/QRCode";
import { Banners, CardRow } from "../../components/ui/CardRow";
import { Panel, Section } from "../../components/ui/Panel";
import { GroupedAddress } from "../../components/ui/AccountParts";
import { FixedGasRow } from "./AccountCard";
import { ActivityInspector, ActivityRow, toActivity, useTxDetails } from "./Activity";
import { InboxModal } from "../Settings/PayRequests";

/**
 * ReceivePage shows where to send LAX to the selected account, in the
 * Overview's design: the wallet's accounts that can receive as chips to
 * switch between; the account's card, lit as the Overview's, with its
 * address as a QR code (its avatar at the middle) for a phone's wallet to
 * scan and whole, grouped, to read out and copy, crossing over to another
 * account's as one is picked; then banners for what to know of it (whether
 * payment requests can reach it, checking it on its device, who can't pay
 * a quantum-safe account), and what it received lately. Asking for an
 * amount is a payment request's: the card's Request an amount, beside Copy
 * address, opens the Payments page's sheet.
 */
export default function ReceivePage() {
  const t = useT();
  const navigate = useNavigate();
  const offline = useOfflineMode();
  const { info, account, select } = useWallet();
  const stagger = useStagger();
  if (!info) return null;
  if (!account) {
    return (
      <div className={`p-5 ${PAGE_WIDE}`}>
        <Notice
          tone="info"
          action={
            <Link to="/" className="btn btn-tinted">
              {t("wallet.welcome.cta")}
            </Link>
          }
        >
          {t("wallet.noAccount")}
        </Notice>
      </div>
    );
  }
  const label = accountLabel(account, info.accounts, t);
  const receiving = info.accounts.filter(canReceive);
  return (
    <div className={`flex flex-col gap-5 p-5 ${PAGE_WIDE}`}>
      {/* The accounts it can be, to switch between */}
      {receiving.length > 1 && (
        <div className="-mx-1 flex gap-2 overflow-x-auto px-1 pb-1">
          {receiving.map((a) => {
            const on = a.id === account.id;
            return (
              <motion.button
                key={a.id}
                type="button"
                whileTap={{ scale: 0.96 }}
                onClick={() => !on && select(a.id).catch(() => {})}
                aria-pressed={on}
                className={`flex h-8 shrink-0 items-center gap-2 rounded-full pr-3.5 pl-1 text-sm font-medium transition-colors ${
                  on ? "bg-brand-muted text-brand" : "bg-muted text-foreground/80 hover:bg-selected"
                }`}
              >
                <AddressAvatar address={a.address} size={24} />
                {accountLabel(a, info.accounts, t)}
              </motion.button>
            );
          })}
        </div>
      )}

      {/* The address, to scan or to copy, as the page's one subject: another account's crossing over it */}
      <GlowCard {...stagger} aria-label={t("wallet.receive.title")} wash>
        <AnimatePresence mode="wait" initial={false}>
          <motion.div
            key={account.address}
            initial={{ opacity: 0, scale: 0.97, filter: "blur(4px)" }}
            animate={{ opacity: 1, scale: 1, filter: "blur(0px)" }}
            exit={{ opacity: 0, scale: 0.97, filter: "blur(4px)", transition: { duration: 0.15 } }}
            transition={{ type: "spring", bounce: 0, visualDuration: 0.35 }}
            // Its parts aren't the card's stagger's: mounted after it has run (another account's), they'd stay hidden
            className="flex flex-col items-center gap-5 py-3 text-center"
          >
            <motion.div className="relative rounded-3xl bg-white p-3 shadow-[0_12px_40px_-12px_rgb(0_0_0/45%)] ring-1 ring-black/5">
              {/* Highest error correction, so the avatar over its middle leaves it readable */}
              <QRCode value={account.address} label={t("wallet.receive.qr")} level="H" />
              <span className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2 rounded-full bg-white p-1">
                <AddressAvatar address={account.address} size={36} />
              </span>
            </motion.div>
            <motion.div className="flex max-w-md flex-col items-center gap-1.5">
              <span className="text-lg font-semibold">{label}</span>
              <GroupedAddress address={account.address} className="selectable text-[15px] leading-relaxed" />
            </motion.div>
            <motion.div className="flex flex-wrap justify-center gap-3">
              <CopyAddress address={account.address} />
              {/* Asking for an amount is a payment request's: the Payments page's sheet */}
              {!offline && (
                <motion.button
                  type="button"
                  whileTap={{ scale: 0.96 }}
                  onClick={() => navigate("/payments?new=1")}
                  className="btn btn-flat btn-lg rounded-full px-5"
                >
                  <HandCoins className="size-4" />
                  {t("payreq.receiveRow.title")}
                </motion.button>
              )}
            </motion.div>
            <motion.p className="max-w-md text-sm text-muted-foreground">{t("wallet.receive.desc")}</motion.p>
          </motion.div>
        </AnimatePresence>
      </GlowCard>

      {/* What to know of it: whether requests reach it, checking it on its device, who can't pay it */}
      <Banners>
        {!offline && !account.watchOnly && <InboxBanner key={account.id} account={account} label={label} />}
        {account.hardware && <VerifyOnDevice key={account.address} account={account} />}
        {account.kind === "pq" && <FixedGasRow />}
      </Banners>

      {!offline && <RecentlyReceived address={account.address} />}
    </div>
  );
}

/** CopyAddress is the card's main action: the address copied, the button saying so for a moment. */
function CopyAddress({ address }: { address: string }) {
  const t = useT();
  const [copied, setCopied] = useState(false);
  return (
    <motion.button
      type="button"
      whileTap={{ scale: 0.96 }}
      className="btn btn-primary btn-lg min-w-48 rounded-full px-5"
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(address);
          setCopied(true);
          window.setTimeout(() => setCopied(false), 1500);
        } catch {
          /* clipboard denied: the address stays selectable */
        }
      }}
    >
      <AnimatePresence mode="popLayout" initial={false}>
        <motion.span
          key={copied ? "done" : "copy"}
          className="flex items-center gap-2"
          initial={{ opacity: 0, y: 6 }}
          animate={{ opacity: 1, y: 0 }}
          exit={{ opacity: 0, y: -6 }}
          transition={{ type: "spring", bounce: 0, visualDuration: 0.25 }}
        >
          {copied ? <Check className="size-4" /> : <Copy className="size-4" />}
          {copied ? t("common.copied") : t("wallet.receive.copy")}
        </motion.span>
      </AnimatePresence>
    </motion.button>
  );
}

/**
 * InboxBanner says when payment requests can't be sent straight to the
 * account yet (its payment inbox, docs/payment-requests-spec.md §6 isn't
 * open), with Turn on, which asks first as Settings does (InboxModal: what
 * announcing it makes public, a device's confirmation). Open, it says
 * nothing.
 */
function InboxBanner({ account, label }: { account: WalletAccount; label: string }) {
  const t = useT();
  const [status, setStatus] = useState<InboxStatus | null>(null);
  const [asking, setAsking] = useState(false);
  useEffect(() => {
    let alive = true;
    api.inboxStatus(account.id).then(
      (s) => alive && setStatus(s),
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [account.id]);
  if (!status) return null;
  const open = status.state === "open";
  return (
    <>
      {/* Open, there's nothing to say: only an account requests can't reach yet has a banner */}
      {!open && (
        <CardRow
          tone="info"
          icon={Inbox}
          title={t("payreq.inboxBanner.offTitle")}
          desc={t("payreq.inboxBanner.offDesc")}
          action={
            <button type="button" className="btn btn-tinted shrink-0" onClick={() => setAsking(true)}>
              {t("payreq.inboxBanner.turnOn")}
            </button>
          }
        />
      )}
      <InboxModal
        asking={asking ? "open" : null}
        account={account}
        label={label}
        status={status}
        onClose={() => setAsking(false)}
        onDone={(s) => {
          setStatus(s);
          setAsking(false);
        }}
      />
    </>
  );
}

/** How many of the account's newest payments in its Recently received shows. */
const RECENT_IN = 5;

/**
 * RecentlyReceived is what came to the account lately, from the summary:
 * its newest few received items, by day, opening in the inspector, one
 * arriving while the page shows dropping in at the top. Nothing while it
 * has received none.
 */
function RecentlyReceived({ address }: { address: string }) {
  const t = useT();
  const stagger = useStagger();
  const now = useNow(5000);
  const { view } = useSummary(address);
  const rows = useMemo(
    () =>
      view
        ? view.transactions
            .map((tx) => toActivity(tx, view.address, false))
            .filter((a) => a.kind === "in" || a.kind === "mined")
            .slice(0, RECENT_IN)
        : [],
    [view],
  );
  const { opened, setOpened, details, toggle } = useTxDetails(rows);
  const head = view?.headBlock ?? 0;
  const openedRow = rows.find((a) => a.key === opened) ?? null;
  if (rows.length === 0) return null;
  return (
    <Section title={t("wallet.receive.recent")}>
      <Panel className="overflow-hidden">
        <motion.ul {...stagger} className="flex flex-col divide-y divide-border">
          <AnimatePresence initial={false}>
            {rows.map((a) => (
              <ActivityRow key={a.key} a={a} opened={opened === a.key} onToggle={toggle} head={head} now={now} />
            ))}
          </AnimatePresence>
        </motion.ul>
      </Panel>
      <ActivityInspector
        a={openedRow}
        details={openedRow ? details[openedRow.hash] : undefined}
        head={head}
        onClose={() => setOpened(null)}
      />
    </Section>
  );
}

/**
 * VerifyOnDevice shows a hardware wallet account's address on its device,
 * for the user to compare with the one on the page: what the computer
 * shows could have been tampered with, what the device shows can't. Rows
 * of the address card: the check, and what went wrong showing it.
 */
function VerifyOnDevice({ account }: { account: WalletAccount }) {
  const t = useT();
  const device = DEVICE_NAME[account.hardware || "ledger"];
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => setDone(false), [account.address]);
  const verify = async () => {
    setBusy(true);
    setError(null);
    setDone(false);
    try {
      await api.hardwareShowAddress(account.address);
      setDone(true);
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };
  return (
    <>
      <CardRow
        tone={done ? "good" : "info"}
        icon={done ? ShieldCheck : Usb}
        title={t("hardware.verify.title", { device })}
        desc={
          busy
            ? t("hardware.verify.busy", { device })
            : done
              ? t("hardware.verify.done", { device })
              : t("hardware.verify.desc", { device })
        }
        action={
          <button type="button" className="btn btn-tinted shrink-0" disabled={busy} onClick={verify}>
            {busy ? <Loader2 className="size-3.5 animate-spin" /> : <ShieldCheck className="size-3.5" />}
            {t("hardware.verify.cta", { device })}
          </button>
        }
      />
      {error && (
        <CardRow tone="critical" icon={OctagonAlert} title={t("hardware.verify.failed", { device })} desc={error} />
      )}
    </>
  );
}
