import { ScrollText, Usb } from "lucide-react";
import type { SettingsPage } from "../../../lib/settingsSheet";
import { useWallet } from "../../../lib/wallet";
import { useT } from "../../../i18n";
import { AddAccounts, ImportAccounts } from "./Add";
import { FindAccounts } from "./Find";
import { FindHardwareAccounts } from "./Hardware";
import { DEVICE_NAME } from "../../../components/hardware/Device";
import { DrillIn } from "./flow";
import { UpgradeQuantumSafe } from "./UpgradeQuantumSafe";
import { ActivateQuantumSafe } from "./ActivateQuantumSafe";
import { CreateQuantumSafe } from "./CreateQuantumSafe";
import type { WalletAccount } from "../../../lib/api";
import { useNavigate } from "react-router-dom";
import { useSettingsSheet } from "../../../lib/settingsSheet";

/**
 * AccountPage is a page the Accounts section drills into: adding accounts,
 * importing them, or finding more of a recovery phrase's or a hardware
 * wallet's. Leaving it, or finishing, comes
 * back to the list, where the account added is the one selected.
 */
export function AccountPage({ page, onLeave }: { page: SettingsPage; onLeave: () => void }) {
  const t = useT();
  const wallet = useWallet();
  const sheet = useSettingsSheet();
  const parent = t("settings.section.accounts");

  if (page.kind === "accounts.find") {
    // A phrase removed meanwhile (by another tool) has nothing to find
    const seed = wallet.info?.seeds.find((s) => s.id === page.seedId);
    if (!seed) return null;
    return (
      <DrillIn
        title={t("wallet.find.cta")}
        subtitle={
          <span className="flex items-center gap-1.5">
            <ScrollText className="size-4" />
            {seed.name}
          </span>
        }
        parent={parent}
        onLeave={onLeave}
      >
        <FindAccounts seed={seed} onLeave={onLeave} onDone={onLeave} />
      </DrillIn>
    );
  }
  if (page.kind === "accounts.findHardware") {
    // A hardware wallet whose last account went meanwhile has nothing to find
    const hw = page.wallet ? wallet.info?.hardwareWallets.find((w) => w.id === page.wallet) : null;
    if (page.wallet && !hw) return null;
    return (
      <DrillIn
        title={t("wallet.find.cta")}
        subtitle={
          <span className="flex items-center gap-1.5">
            <Usb className="size-4" />
            {hw?.name ?? DEVICE_NAME[page.device]}
          </span>
        }
        parent={parent}
        onLeave={onLeave}
      >
        <FindHardwareAccounts kind={page.device} wallet={hw ?? null} onLeave={onLeave} onDone={onLeave} />
      </DrillIn>
    );
  }
  if (page.kind === "accounts.import" || page.kind === "accounts.watch") {
    return (
      <DrillIn title={t("wallet.accounts.importTitle")} parent={parent} onLeave={onLeave}>
        <ImportAccounts
          initial={page.kind === "accounts.watch" ? "watch" : undefined}
          onLeave={onLeave}
          onDone={onLeave}
        />
      </DrillIn>
    );
  }
  if (page.kind === "accounts.upgradePQ") return <Upgrade parent={parent} onLeave={onLeave} />;
  if (page.kind === "accounts.createPQ") {
    // On, once made, to its activation, as from Create accounts
    return (
      <DrillIn title={t("wallet.accounts.createTitle")} parent={parent} onLeave={onLeave}>
        <CreateQuantumSafe
          lead={t("pq.create.kind")}
          onBack={onLeave}
          onDone={(id) => sheet.setPage({ kind: "accounts.activatePQ", id })}
        />
      </DrillIn>
    );
  }
  if (page.kind === "accounts.activatePQ") {
    // Found by its id whatever its state: once paid it's activating, and the flow follows it to the end
    const account = wallet.info?.accounts.find((a) => a.id === page.id && a.kind === "pq");
    if (!account) return null;
    return <Activate account={account} parent={parent} onLeave={onLeave} />;
  }
  return (
    <DrillIn title={t("wallet.accounts.createTitle")} parent={parent} onLeave={onLeave}>
      <AddAccounts onLeave={onLeave} onDone={onLeave} />
    </DrillIn>
  );
}

/**
 * Activate is a quantum-safe account's activation, paid by a standard
 * account, ending on the account's Overview.
 */
function Activate({ account, parent, onLeave }: { account: WalletAccount; parent: string; onLeave: () => void }) {
  const t = useT();
  const navigate = useNavigate();
  const sheet = useSettingsSheet();
  const wallet = useWallet();
  return (
    <DrillIn title={t("pq.activate.title")} parent={parent} onLeave={onLeave}>
      <ActivateQuantumSafe
        account={account}
        lead={t("pq.activate.title")}
        onBack={onLeave}
        onDone={() => {
          onLeave();
          sheet.setOpen(false);
          wallet.select(account.id);
          navigate("/");
        }}
      />
    </DrillIn>
  );
}

/** Upgrade is the upgrade to a quantum-safe account, ending on that account's Overview. */
function Upgrade({ parent, onLeave }: { parent: string; onLeave: () => void }) {
  const t = useT();
  const navigate = useNavigate();
  const sheet = useSettingsSheet();
  const wallet = useWallet();
  return (
    <DrillIn title={t("pq.upgrade.title")} parent={parent} onLeave={onLeave}>
      <UpgradeQuantumSafe
        lead={t("pq.upgrade.title")}
        onBack={onLeave}
        onDone={(into) => {
          onLeave();
          sheet.setOpen(false);
          if (into) wallet.select(into);
          navigate("/");
        }}
      />
    </DrillIn>
  );
}
