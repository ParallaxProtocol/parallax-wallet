import { useEffect, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { motion } from "motion/react";
import { HandCoins, Loader2, OctagonAlert, ShieldCheck, Usb } from "lucide-react";
import { api, walletError, type WalletAccount } from "../../lib/api";
import { DEVICE_NAME } from "../../components/hardware/Device";
import { accountLabel, useWallet } from "../../lib/wallet";
import { useT } from "../../i18n";
import { CopyButton, Notice } from "../../components/ui/bits";
import { Address } from "./common";
import { GlowCard } from "../../components/ui/GlowCard";
import { PAGE_WIDE } from "../../lib/layout";
import { STAGGER, useStagger } from "../../lib/motion";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { QRCode } from "../../components/ui/QRCode";
import { CardRow, CardRows } from "../../components/ui/CardRow";
import { FixedGasRow } from "./AccountCard";

/**
 * ReceivePage shows where to send LAX to the selected account: its address
 * in full, to copy, and as a QR code for a phone's wallet to scan. A
 * hardware wallet's account can be shown on its device too, to check the
 * address there before sharing it. Asking for an amount is a payment
 * request's, on the Payments page, which its last row opens.
 */
export default function ReceivePage() {
  const t = useT();
  const navigate = useNavigate();
  const { info, account } = useWallet();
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
  return (
    <div className={`flex flex-col gap-5 p-5 ${PAGE_WIDE}`}>
      {/* The address, to scan or to copy, as the page's one subject */}
      <GlowCard {...stagger} aria-label={t("wallet.receive.title")}>
        <div className="flex flex-col items-center gap-6 py-4 text-center">
          <motion.div variants={STAGGER.item} className="flex flex-col items-center gap-2">
            <AddressAvatar address={account.address} size={44} />
            <span className="text-lg font-semibold">{label}</span>
            <span className="text-sm text-muted-foreground">{t("wallet.receive.title")}</span>
          </motion.div>
          <motion.div
            variants={STAGGER.item}
            className="rounded-3xl bg-white p-3 shadow-[0_12px_40px_-12px_rgb(0_0_0/45%)] ring-1 ring-black/5"
          >
            <QRCode value={account.address} label={t("wallet.receive.qr")} />
          </motion.div>
          <motion.div variants={STAGGER.item} className="flex w-full flex-col items-center gap-6">
            <Address value={account.address} className="max-w-md text-lg leading-relaxed" />
            <CopyButton value={account.address} label flat className="btn-lg min-w-48" />
          </motion.div>
          <motion.p variants={STAGGER.item} className="max-w-md text-muted-foreground">
            {t("wallet.receive.desc")}
          </motion.p>
        </div>
        {/* Checking it on the device it belongs to; who can't pay a quantum-safe account */}
        <CardRows className="mt-2">
          {account.hardware && <VerifyOnDevice key={account.address} account={account} />}
          {account.kind === "pq" && <FixedGasRow />}
          <CardRow
            tone="info"
            icon={HandCoins}
            title={t("payreq.receiveRow.title")}
            desc={t("payreq.receiveRow.desc")}
            label={t("payreq.receiveRow.title")}
            onClick={() => navigate("/payments?new=1")}
          />
        </CardRows>
      </GlowCard>
    </div>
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
