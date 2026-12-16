import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { motion } from "motion/react";
import { ArrowDownLeft, ArrowUpRight, HandCoins, Landmark, TriangleAlert } from "lucide-react";
import { api, type WalletAccount } from "../../lib/api";
import { formatBalanceAmount, formatLax, shortHex } from "../../lib/format";
import { STAGGER } from "../../lib/motion";
import { canReceive, canSend, useWallet } from "../../lib/wallet";
import { useT } from "../../i18n";
import { Counter } from "../../components/ui/Counter";
import { CopyButton } from "../../components/ui/bits";
import { CardRow } from "../../components/ui/CardRow";
import { Tooltip } from "../../components/ui/Tooltip";
import { AccountBadge, GroupedAddress } from "../../components/ui/AccountParts";
import { AddressAvatar } from "../../components/ui/AddressAvatar";

/*
 * The parts of an account's card on its Overview, shared by a standard
 * account's and a quantum-safe one's, so the two stay alike.
 */

/**
 * DamagedRow is the account card's row telling what of the wallet's was
 * found damaged as it opened (backend/sealed.go): set aside, or taken from
 * its last good copy. The keys and the recovery phrases aren't among it.
 */
export function DamagedRow({ damaged }: { damaged: string[] }) {
  const t = useT();
  const { refresh } = useWallet();
  return (
    <CardRow
      tone="warn"
      icon={TriangleAlert}
      title={t("wallet.damaged.title")}
      desc={t("wallet.damaged.desc", { what: damaged.map((d) => t(`wallet.damaged.${d}`)).join(", ") })}
      action={
        <button
          type="button"
          className="btn btn-tinted shrink-0"
          onClick={() =>
            api
              .walletDismissDamaged()
              .then(refresh)
              .catch(() => {})
          }
        >
          {t("common.done")}
        </button>
      }
    />
  );
}

/**
 * FixedGasRow is a quantum-safe account's card row (its Receive's, and
 * its Overview's until it's activated) about who can't pay it: some
 * exchanges and mining pools send with a fixed 21,000 gas, which a
 * quantum-safe account's receiving takes more than, so their payment
 * fails. Receiving from them on a standard account and sending it on
 * works (docs/virtual-sphincsplus-spec.md §16.6).
 */
export function FixedGasRow() {
  const t = useT();
  return (
    <CardRow tone="warn" icon={Landmark} title={t("pq.receive.fixedGasTitle")} desc={t("pq.receive.fixedGasDesc")} />
  );
}

/**
 * AccountHead is the top of an account's card: who it is, by its avatar,
 * name and badge, its address (the whole of it where the card has room,
 * shortened where it hasn't) to copy, and at its end `aside`. A
 * quantum-safe account's shows from its creation, before its activation.
 */
export function AccountHead({ account, label, aside }: { account: WalletAccount; label: string; aside?: ReactNode }) {
  return (
    <motion.div variants={STAGGER.item} className="flex items-center gap-3">
      <AddressAvatar address={account.address} size={36} />
      <div className="@container flex min-w-0 flex-1 flex-col">
        <span className="flex items-center gap-2">
          <span className="truncate font-semibold">{label}</span>
          <AccountBadge account={account} />
        </span>
        <span className="flex items-center gap-1 text-sm text-muted-foreground">
          <span className="hidden @md:inline">
            <GroupedAddress address={account.address} />
          </span>
          <Tooltip content={account.address} mono>
            <span className="font-mono @md:hidden">{shortHex(account.address, 8, 6)}</span>
          </Tooltip>
          <CopyButton value={account.address} className="-my-1" />
        </span>
      </div>
      {aside}
    </motion.div>
  );
}

/**
 * BalanceFigure is an account's balance as its card shows it, large, with
 * where it was read under it, and a note on it after (a quantum-safe
 * account's fee reserve).
 */
export function BalanceFigure({
  balanceWei,
  status,
  note,
}: {
  balanceWei: string | undefined;
  status: ReactNode;
  note?: ReactNode;
}) {
  const t = useT();
  return (
    <motion.div variants={STAGGER.item} className="flex flex-col gap-1">
      <span className="text-sm font-medium text-muted-foreground">{t("wallet.balance")}</span>
      <span className="flex items-baseline gap-2.5">
        <span className="bg-gradient-to-br from-foreground via-foreground to-[var(--app-brand)] bg-clip-text text-5xl font-semibold tracking-tight text-transparent tabular-nums">
          {balanceWei ? <Counter value={Number(formatLax(balanceWei, 4))} format={formatBalanceAmount} /> : "—"}
        </span>
        <span className="text-2xl font-medium text-muted-foreground">LAX</span>
      </span>
      <span className="text-sm text-muted-foreground tabular-nums">{status}</span>
      {note && <span className="max-w-xl text-sm text-muted-foreground">{note}</span>}
    </motion.div>
  );
}

/**
 * CardActions are the card's things to do with the account: Send,
 * Receive, and Request (an amount, on the Payments page's sheet). What the account can't do yet (a quantum-safe one before its
 * activation) is shown, greyed out, but not offered.
 */
export function CardActions({ account }: { account: WalletAccount }) {
  const t = useT();
  const action = (to: string, can: boolean, primary: boolean, Icon: typeof ArrowUpRight, label: string) => {
    // Capsules, as the toolbar's and the sheets' main actions
    const className = `btn ${primary ? "btn-primary" : "btn-flat"} btn-lg rounded-full px-5`;
    const body = (
      <>
        <Icon className="size-4" />
        {label}
      </>
    );
    return can ? (
      <Link to={to} className={className}>
        {body}
      </Link>
    ) : (
      <button type="button" className={className} disabled>
        {body}
      </button>
    );
  };
  return (
    <motion.div variants={STAGGER.item} className="flex flex-wrap gap-3">
      {action("/send", canSend(account), true, ArrowUpRight, t("wallet.send"))}
      {action("/receive", canReceive(account), false, ArrowDownLeft, t("wallet.receive"))}
      {action("/payments?new=1", canReceive(account), false, HandCoins, t("wallet.request"))}
    </motion.div>
  );
}
