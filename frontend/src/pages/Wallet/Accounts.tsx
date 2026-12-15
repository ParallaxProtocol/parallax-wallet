import { useEffect, useState, type ReactNode } from "react";
import { useNavigate } from "react-router-dom";
import { AnimatePresence, motion } from "motion/react";
import {
  Check,
  ChevronRight,
  Download,
  FileKey2,
  KeyRound,
  Loader2,
  Lock,
  Pencil,
  Plus,
  ScrollText,
  Search,
  Timer,
  Trash2,
  TriangleAlert,
  Usb,
  X,
  ShieldCheck,
} from "lucide-react";
import {
  api,
  CONFIG_UPDATED_EVENT,
  SeedInfo,
  walletError,
  WalletAccount,
  type HardwareKind,
  type HardwareWalletInfo,
  type SeedScheme,
} from "../../lib/api";
import { DEVICE_NAME } from "../../components/hardware/Device";
import { shortHex } from "../../lib/format";
import { SPRING, STAGGER, useStagger } from "../../lib/motion";
import { accountLabel, groupAccounts, groupKey, hardwarePlace, usePQAvailable, useWallet } from "../../lib/wallet";
import { useT, useTn } from "../../i18n";
import { Panel, Section } from "../../components/ui/Panel";
import { Pill } from "../../components/ui/Pill";
import { RadioMark } from "../../components/ui/Choice";
import { CopyButton, Notice } from "../../components/ui/bits";
import { Tooltip } from "../../components/ui/Tooltip";
import { BackupModal, PasswordModal, RemoveModal, RemoveSeedModal } from "./AccountForms";
import { GroupedAddress, HardwareBadge, QuantumSafeBadge } from "../../components/ui/AccountParts";
import { RevealPhraseModal } from "./Phrase";
import { useSettingsSheet, type SettingsPage } from "../../lib/settingsSheet";
import { AccountPage } from "../Settings/accounts";
import { RemoveWatchOnlyModal } from "./WatchOnly";
import { useDefaultName } from "./accountActions";
import {
  dismissAccountCreate,
  startAccountCreate,
  useAccountCreating,
  type AccountCreating,
} from "../../lib/accountCreating";
import { Select } from "../../components/ui/Select";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { Modal, ModalForm } from "../../components/ui/Modal";
import { useOfflineMode } from "../../lib/offline";

type Action = "backup" | "remove";
type SeedAction = "reveal" | "remove";

/**
 * AccountsSettings is Settings' Accounts section, managing the wallet: its
 * accounts grouped by what keeps their keys (each recovery phrase, with
 * its own accounts and the way to add another; single keys; watch-only
 * accounts), which one the app shows, and their names and backups.
 * Adding accounts, or finding more of a phrase's, drills into a page
 * within the section, and comes back to the list.
 */
export function AccountsSettings() {
  const t = useT();
  const wallet = useWallet();
  const { setOpen, page, setPage } = useSettingsSheet();
  const navigate = useNavigate();
  const [seedAction, setSeedAction] = useState<{ kind: SeedAction; seed: SeedInfo } | null>(null);
  const [action, setAction] = useState<{ kind: Action; account: WalletAccount } | null>(null);
  const creating = useAccountCreating();
  const defaultName = useDefaultName();
  // A Virtual SPHINCS+ account asked for from a phrase, until its warning is read
  const [weakCopy, setWeakCopy] = useState<string | null>(null);

  const info = wallet.info;
  if (!info) return null;
  if (page) return <AccountPage page={page} onLeave={() => setPage(null)} />;
  // Adding accounts takes the wallet password: until there is one, the
  // Welcome page sets it
  const drill = (p: SettingsPage) => {
    if (info.hasPassword) return setPage(p);
    setOpen(false);
    navigate("/");
  };
  const label = (a: WalletAccount) => accountLabel(a, info.accounts, t);
  const close = () => setAction(null);
  const target = action?.account ?? null;

  const groups = groupAccounts(info);
  const ofSeed = (id: string) => groups.find((g) => g.kind === "phrase" && g.seed.id === id)?.accounts ?? [];
  const keys = groups.find((g) => g.kind === "keys")?.accounts ?? [];
  const hardware = groups.flatMap((g) => (g.kind === "hardware" && g.accounts.length > 0 ? [g] : []));
  const watched = groups.find((g) => g.kind === "watch")?.accounts ?? [];
  const row = (a: WalletAccount) => (
    <AccountRow
      account={a}
      label={label(a)}
      selected={a.id === wallet.account?.id}
      onSelect={() => wallet.select(a.id)}
      onAction={(kind) => setAction({ kind, account: a })}
    />
  );

  return (
    <div className="flex flex-col gap-7">
      <Panel className="overflow-hidden">
        {info.accounts.length === 0 && (
          <p className="border-b border-border py-10 text-center text-muted-foreground">{t("wallet.accounts.empty")}</p>
        )}
        <AddRow
          icon={Plus}
          label={t("wallet.accounts.createTitle")}
          onClick={() => drill({ kind: "accounts.add" })}
          chevron
        />
        <div className="border-t border-border">
          <AddRow
            icon={Download}
            label={t("wallet.accounts.importTitle")}
            onClick={() => drill({ kind: "accounts.import" })}
            chevron
          />
        </div>
      </Panel>

      {info.seeds.length > 0 && (
        <Section title={t("wallet.accounts.phrases")} count={info.seeds.length}>
          {info.seeds.map((seed) => (
            <Panel key={seed.id} className="overflow-hidden">
              <SeedRow
                seed={seed}
                count={ofSeed(seed.id).length}
                onAction={(kind) =>
                  kind === "find" ? drill({ kind: "accounts.find", seedId: seed.id }) : setSeedAction({ kind, seed })
                }
              />
              <Rows accounts={ofSeed(seed.id)} row={row} />
              {/* An account being made from it, in place: a Virtual SPHINCS+ one as its checks run */}
              {creating?.seedId === seed.id && (
                <CreatingRow
                  creating={creating}
                  onRetry={() => startAccountCreate(creating.kind, seed.id, creating.name, t, wallet.refresh)}
                />
              )}
              <DeriveRow
                busy={!!creating && !creating.error}
                onNative={() => startAccountCreate("native", seed.id, defaultName, t, wallet.refresh)}
                onQuantumSafe={() =>
                  // A phrase made here for quantum-safe accounts has no other copies to warn of
                  seed.madeHere || weakCopyRead(seed.id)
                    ? startAccountCreate("pq", seed.id, defaultName, t, wallet.refresh)
                    : setWeakCopy(seed.id)
                }
              />
            </Panel>
          ))}
        </Section>
      )}

      {keys.length > 0 && (
        <Section title={t("wallet.accounts.keys")} count={keys.length}>
          <Panel className="overflow-hidden">
            <Rows accounts={keys} row={row} />
          </Panel>
        </Section>
      )}

      {hardware.length > 0 && (
        <Section title={t("hardware.group")} count={hardware.length}>
          {/* A panel for each hardware wallet, headed as a phrase's is */}
          {hardware.map((g) => (
            <Panel key={groupKey(g)} className="overflow-hidden">
              <HardwareRow
                kind={g.device}
                wallet={g.wallet}
                count={g.accounts.length}
                onFind={() => drill({ kind: "accounts.findHardware", device: g.device, wallet: g.wallet?.id ?? "" })}
              />
              <HardwareRows device={g.device} accounts={g.accounts} row={row} />
            </Panel>
          ))}
        </Section>
      )}

      {watched.length > 0 && (
        <Section title={t("offline.watchOnly")} count={watched.length}>
          <Panel className="overflow-hidden">
            <Rows accounts={watched} row={row} />
          </Panel>
        </Section>
      )}

      <BackupModal
        open={action?.kind === "backup"}
        onClose={close}
        account={target}
        label={target ? label(target) : ""}
      />
      <RevealPhraseModal
        open={seedAction?.kind === "reveal"}
        onClose={() => setSeedAction(null)}
        seedId={seedAction?.seed.id ?? null}
      />
      <RemoveSeedModal
        open={seedAction?.kind === "remove"}
        onClose={() => setSeedAction(null)}
        seed={seedAction?.seed ?? null}
      />
      <RemoveModal
        open={action?.kind === "remove" && !target?.watchOnly && !target?.hardware}
        onClose={close}
        account={target}
        label={target ? label(target) : ""}
      />
      <RemoveWatchOnlyModal
        account={action?.kind === "remove" && (target?.watchOnly || target?.hardware) ? target : null}
        label={target ? label(target) : ""}
        onClose={close}
      />
      <WeakCopyModal
        seedId={weakCopy}
        onClose={() => setWeakCopy(null)}
        onGo={(id) => {
          setWeakCopy(null);
          startAccountCreate("pq", id, defaultName, t, wallet.refresh);
        }}
      />
    </div>
  );
}

/** Where it's kept that a phrase's weakest-copy warning was read, so it shows once per phrase. */
const weakCopyKey = (seedId: string) => `pq.weakCopy.${seedId}`;
const weakCopyRead = (seedId: string) => localStorage.getItem(weakCopyKey(seedId)) !== null;

/**
 * WeakCopyModal comes before the first Virtual SPHINCS+ account made from
 * a phrase the wallet has (docs/virtual-sphincsplus-spec.md §6.1): the account is only
 * as safe as every copy of the phrase, wherever else it was typed or kept.
 * A new phrase (Create accounts) has no other copies: none is shown for
 * it (SeedInfo.madeHere). Read, it isn't shown again for that phrase. A
 * warning, so Cancel is the default, Enter's too.
 */
function WeakCopyModal({
  seedId,
  onClose,
  onGo,
}: {
  seedId: string | null;
  onClose: () => void;
  onGo: (seedId: string) => void;
}) {
  const t = useT();
  return (
    <Modal
      open={!!seedId}
      onClose={onClose}
      title={t("pq.derive.weakTitle")}
      icon={<TriangleAlert className="size-4" />}
    >
      <ModalForm
        onSubmit={onClose}
        footer={
          <>
            <button type="submit" className="btn btn-secondary" data-autofocus>
              {t("common.cancel")}
            </button>
            <button
              type="button"
              className="btn btn-primary"
              onClick={() => {
                if (!seedId) return;
                localStorage.setItem(weakCopyKey(seedId), String(Date.now()));
                onGo(seedId);
              }}
            >
              {t("pq.derive.weakCta")}
            </button>
          </>
        }
      >
        <p>{t("pq.derive.weakBody")}</p>
      </ModalForm>
    </Modal>
  );
}

/**
 * SecuritySettings is Settings' Security section: the wallet's password,
 * and how long the wallet stays unlocked. Shown once the wallet has a
 * password.
 */
export function SecuritySettings() {
  const t = useT();
  const [changing, setChanging] = useState(false);
  return (
    <>
      <Panel className="flex h-full flex-col divide-y divide-border">
        <div className="flex items-center gap-3.5 p-5">
          <Lock className="size-5 shrink-0 text-brand" strokeWidth={1.75} aria-hidden />
          <div className="flex min-w-0 flex-1 flex-col gap-0.5">
            <span>{t("wallet.walletPassword")}</span>
            <span className="text-sm text-muted-foreground">{t("wallet.securityDesc")}</span>
          </div>
          <button type="button" className="btn btn-tinted btn-sm shrink-0" onClick={() => setChanging(true)}>
            {t("wallet.changePassword.title")}
          </button>
        </div>
        <AutoLockRow />
      </Panel>
      <PasswordModal open={changing} onClose={() => setChanging(false)} />
    </>
  );
}

/** Rows lists a group's accounts, one after another as they first show. */
function Rows({ accounts, row }: { accounts: WalletAccount[]; row: (a: WalletAccount) => ReactNode }) {
  const stagger = useStagger();
  if (accounts.length === 0) return null;
  return (
    <motion.ul {...stagger} className="divide-y divide-border border-b border-border last:border-b-0">
      {accounts.map((a) => (
        <motion.li variants={STAGGER.item} key={a.id}>
          {row(a)}
        </motion.li>
      ))}
    </motion.ul>
  );
}

/**
 * AccountRow is one account: whether it's the one shown, its name
 * (renamable), its address, and its backup. An account of a recovery
 * phrase is backed up by the phrase, whose state its group shows.
 */
function AccountRow({
  account,
  label,
  selected,
  onSelect,
  onAction,
}: {
  account: WalletAccount;
  label: string;
  selected: boolean;
  onSelect: () => void;
  onAction: (a: Action) => void;
}) {
  const t = useT();
  const wallet = useWallet();
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState(account.name);
  const [error, setError] = useState<string | null>(null);
  // A key of its own, backed up by its keystore file: not a phrase's
  // account, quantum-safe ones included, whose backup is the phrase
  const single = !account.watchOnly && !account.fromSeed && !account.hardware && account.kind !== "pq";
  const place = account.hardware ? hardwarePlace(account) : null;

  const rename = async () => {
    try {
      await api.walletRename(account.id, name);
      setEditing(false);
      setError(null);
      await wallet.refresh();
    } catch (e) {
      setError(walletError(e, t));
    }
  };

  return (
    <div
      className={`group flex flex-col gap-2 px-4 py-3.5 transition-colors ${selected ? "bg-selected/60" : "hover:bg-hover"}`}
    >
      <div className="flex items-center gap-3.5">
        {/* The row picks the account the wallet shows, as a list in Settings would */}
        <button
          type="button"
          onClick={onSelect}
          aria-pressed={selected}
          aria-label={t("wallet.accounts.show", { name: label })}
          className="rounded-full"
        >
          <RadioMark selected={selected} className="hover:border-foreground/40" />
        </button>
        <AddressAvatar address={account.address} size={40} />
        <div className="@container flex min-w-0 flex-1 flex-col gap-0.5">
          {editing ? (
            <RenameForm
              value={name}
              placeholder={label}
              onChange={setName}
              onSave={rename}
              onCancel={() => {
                setName(account.name);
                setEditing(false);
              }}
            />
          ) : (
            <div className="flex items-center gap-2">
              <span className="truncate">{label}</span>
              {/* Beside its phrase's standard accounts, it says what it is */}
              {account.kind === "pq" && <QuantumSafeBadge />}
              {single && !account.backedUp && <Pill tone="warn">{t("wallet.accounts.noBackup")}</Pill>}
            </div>
          )}
          <div className="flex min-w-0 items-center gap-1 text-sm text-muted-foreground">
            {/* The whole address, grouped as a card number is, where the row
                has room for it; shortened where it hasn't */}
            <span className="hidden @md:inline">
              <GroupedAddress address={account.address} />
            </span>
            <Tooltip content={account.address} mono>
              <span className="font-mono @md:hidden">{shortHex(account.address, 12, 10)}</span>
            </Tooltip>
            <CopyButton value={account.address} className="-my-1" />
            {/* Where under its phrase: a number along the standard path, the path itself along another */}
            {/* Where on its device: a number along its path, its group naming the
                path where it has several; a path of none of them in full */}
            {account.hardware && (
              <Tooltip content={account.hardwarePath} mono>
                <span className={`ml-1 truncate ${place ? "" : "font-mono"}`}>
                  {place ? `#${place.index + 1}` : account.hardwarePath}
                </span>
              </Tooltip>
            )}
            {account.fromSeed && (
              <Tooltip content={account.seedPath} mono>
                <span className={`ml-1 truncate ${account.seedStandard ? "" : "font-mono"}`}>
                  {account.seedStandard ? `#${account.seedIndex + 1}` : account.seedPath}
                </span>
              </Tooltip>
            )}
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {single && (
            <button type="button" className="btn btn-tinted btn-sm" onClick={() => onAction("backup")}>
              <FileKey2 className="size-3.5" />
              {t("wallet.backup.cta")}
            </button>
          )}
          <RowActions
            onRename={() => setEditing(true)}
            onRemove={() => onAction("remove")}
            removeLabel={t("wallet.remove.title")}
          />
        </div>
      </div>
      {error && <Notice tone="critical">{error}</Notice>}
    </div>
  );
}

/**
 * SeedRow heads a recovery phrase's group: its name (renamable), its
 * state, and what can be done with it: showing it (and confirming it was
 * written down), finding more of its accounts, renaming and removing it.
 */
function SeedRow({
  seed,
  count,
  onAction,
}: {
  seed: SeedInfo;
  /** Its accounts, its quantum-safe ones among them. */
  count: number;
  onAction: (a: SeedAction | "find") => void;
}) {
  const t = useT();
  const tn = useTn();
  const wallet = useWallet();
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState(seed.name);
  const [error, setError] = useState<string | null>(null);

  const rename = async () => {
    try {
      await api.walletRenameSeed(seed.id, name);
      setEditing(false);
      setError(null);
      await wallet.refresh();
    } catch (e) {
      setError(walletError(e, t));
    }
  };

  return (
    <div className="group flex flex-col gap-2 border-b border-border bg-background/30 px-4 py-3.5">
      <div className="flex items-center gap-3.5">
        {/* Amber until it's backed up */}
        <ScrollText
          className={`size-5 shrink-0 ${seed.confirmed ? "text-brand" : "text-warn-ink"}`}
          strokeWidth={1.75}
          aria-hidden
        />
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          {editing ? (
            <RenameForm
              value={name}
              onChange={setName}
              onSave={rename}
              onCancel={() => {
                setName(seed.name);
                setEditing(false);
              }}
            />
          ) : (
            <div className="flex items-center gap-2">
              <span className="truncate font-semibold">{seed.name}</span>
              {seed.hasPassphrase && <Pill>{t("wallet.passphrase.badge")}</Pill>}
            </div>
          )}
          <span className="text-sm text-muted-foreground">
            <span className={seed.confirmed ? "" : "text-warn-ink"}>
              {seed.confirmed ? t("wallet.phrase.statusConfirmed") : t("wallet.phrase.statusUnconfirmed")}
            </span>
            {" · "}
            {tn("wallet.phrase.accounts", count)}
          </span>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <button type="button" className="btn btn-tinted btn-sm" onClick={() => onAction("reveal")}>
            {seed.confirmed ? t("wallet.phrase.show") : t("wallet.phrase.showConfirm")}
          </button>
          <button type="button" className="btn btn-tinted btn-sm" onClick={() => onAction("find")}>
            <Search className="size-3.5" />
            {t("wallet.find.cta")}
          </button>
          <RowActions
            onRename={() => setEditing(true)}
            onRemove={() => onAction("remove")}
            removeLabel={t("wallet.removeSeed.title")}
          />
        </div>
      </div>
      {error && <Notice tone="critical">{error}</Notice>}
    </div>
  );
}

/** The paths a device's accounts are gathered by, its default first; "other" for a path of none of them. */
const PLACES: Record<HardwareKind, (SeedScheme | "other")[]> = {
  ledger: ["ledgerlive", "standard", "legacy", "other"],
  trezor: ["standard", "ledgerlive", "legacy", "other"],
};

/**
 * HardwareRows lists a hardware wallet's accounts by the path they are on,
 * each path's in index order under its name, where they are on more than
 * one; on one, they are one list as a phrase's are.
 */
function HardwareRows({
  device,
  accounts,
  row,
}: {
  device: HardwareKind;
  accounts: WalletAccount[];
  row: (a: WalletAccount) => ReactNode;
}) {
  const t = useT();
  const placed = accounts.map((a) => ({ a, place: hardwarePlace(a) }));
  const groups = PLACES[device]
    .map((scheme) => ({
      scheme,
      accounts: placed
        .filter(({ place }) => (place?.scheme ?? "other") === scheme)
        .sort((x, y) => (x.place?.index ?? 0) - (y.place?.index ?? 0))
        .map(({ a }) => a),
    }))
    .filter((g) => g.accounts.length > 0);
  if (groups.length < 2) return <Rows accounts={groups[0]?.accounts ?? []} row={row} />;
  return (
    <>
      {groups.map((g) => (
        <div key={g.scheme}>
          <div className="border-b border-border px-4 pt-3 pb-1.5 text-sm font-medium text-muted-foreground">
            {g.scheme === "other" ? t("hardware.place.other") : t(`wallet.import.scheme.${g.scheme}`)}
          </div>
          <Rows accounts={g.accounts} row={row} />
        </div>
      ))}
    </>
  );
}

/**
 * HardwareRow heads a hardware wallet's group: its name (renamable), the
 * kind of device it is on, how many of its accounts the wallet has, and
 * finding more of them on the device. Accounts no device has said the
 * wallet of yet are headed by the kind of device alone.
 */
function HardwareRow({
  kind,
  wallet: hw,
  count,
  onFind,
}: {
  kind: HardwareKind;
  wallet: HardwareWalletInfo | null;
  count: number;
  onFind: () => void;
}) {
  const t = useT();
  const tn = useTn();
  const wallet = useWallet();
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState(hw?.name ?? "");
  const [error, setError] = useState<string | null>(null);

  const rename = async () => {
    if (!hw) return;
    try {
      await api.walletRenameHardware(hw.id, name);
      setEditing(false);
      setError(null);
      await wallet.refresh();
    } catch (e) {
      setError(walletError(e, t));
    }
  };

  return (
    <div className="group flex flex-col gap-2 border-b border-border bg-background/30 px-4 py-3.5">
      <div className="flex items-center gap-3.5">
        <Usb className="size-5 shrink-0 text-brand" strokeWidth={1.75} aria-hidden />
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          {editing && hw ? (
            <RenameForm
              value={name}
              onChange={setName}
              onSave={rename}
              onCancel={() => {
                setName(hw.name);
                setEditing(false);
              }}
            />
          ) : (
            <div className="flex items-center gap-2">
              <span className="truncate font-semibold">{hw?.name ?? DEVICE_NAME[kind]}</span>
              {hw && <HardwareBadge kind={kind} />}
            </div>
          )}
          <span className="text-sm text-muted-foreground">
            {tn("wallet.phrase.accounts", count)}
            {!hw && ` · ${t("hardware.wallet.unknown", { device: DEVICE_NAME[kind] })}`}
          </span>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          <button type="button" className="btn btn-tinted btn-sm" onClick={onFind}>
            <Search className="size-3.5" />
            {t("wallet.find.cta")}
          </button>
          {hw && (
            <Tooltip content={t("wallet.accounts.rename")}>
              <button
                type="button"
                className="btn btn-ghost btn-sm btn-icon opacity-0 transition-opacity group-focus-within:opacity-100 group-hover:opacity-100"
                onClick={() => setEditing(true)}
                aria-label={t("wallet.accounts.rename")}
              >
                <Pencil className="size-3.5" />
              </button>
            </Tooltip>
          )}
        </div>
      </div>
      {error && <Notice tone="critical">{error}</Notice>}
    </div>
  );
}

/**
 * CreatingRow is an account being made from the phrase, in the place its
 * row will take: a spinner where its avatar goes, its name, and, for a
 * Virtual SPHINCS+ one, how far its checks have come; failed, why, with
 * another try.
 */
function CreatingRow({ creating, onRetry }: { creating: AccountCreating; onRetry: () => void }) {
  const t = useT();
  const p = creating.progress;
  const status = creating.error
    ? creating.error
    : p?.stage === "signatures"
      ? t("pq.creating.keys", { done: p.done, total: p.total })
      : p?.stage === "dryRun"
        ? t("pq.creating.dryRun")
        : creating.kind === "pq"
          ? t("pq.creating.start")
          : t("wallet.creating");
  return (
    <motion.div
      initial={{ opacity: 0 }}
      animate={{ opacity: 1 }}
      transition={SPRING}
      role="status"
      className="flex items-center gap-3.5 border-b border-border px-4 py-3.5"
    >
      {/* Where its radio goes: nothing to show yet */}
      <span className="size-5 shrink-0" aria-hidden />
      <span className="grid size-10 shrink-0 place-items-center rounded-full bg-muted">
        {creating.error ? (
          <X className="size-4 text-critical-ink" />
        ) : (
          <Loader2 className="size-4 animate-spin text-muted-foreground" />
        )}
      </span>
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <div className="flex items-center gap-2">
          <span className="truncate">{creating.name}</span>
          {creating.kind === "pq" && <QuantumSafeBadge />}
        </div>
        <span className={`text-sm ${creating.error ? "text-critical-ink" : "text-muted-foreground tabular-nums"}`}>
          {status}
        </span>
      </div>
      {creating.error && (
        <div className="flex shrink-0 items-center gap-1">
          <button type="button" className="btn btn-ghost btn-sm" onClick={dismissAccountCreate}>
            {t("wallet.creating.dismiss")}
          </button>
          <button type="button" className="btn btn-tinted btn-sm" onClick={onRetry}>
            {t("wallet.creating.retry")}
          </button>
        </div>
      )}
    </motion.div>
  );
}

/**
 * DeriveRow is a phrase group's "New account from this phrase": it folds
 * open in place to the two kinds of account a phrase makes, a native one
 * or a Virtual SPHINCS+ one (not on an offline signer, nor on a network
 * without the contracts), each made in place in the group (CreatingRow).
 */
function DeriveRow({
  onNative,
  onQuantumSafe,
  busy,
}: {
  onNative: () => void;
  onQuantumSafe: () => void;
  /** One is being made: another waits for it. */
  busy?: boolean;
}) {
  const t = useT();
  const offline = useOfflineMode();
  const quantumSafe = usePQAvailable() && !offline;
  const [open, setOpen] = useState(false);
  const option = (Icon: typeof Plus, title: string, desc: string, onClick: () => void, disabled?: boolean) => (
    <button
      type="button"
      disabled={disabled}
      onClick={() => {
        setOpen(false);
        onClick();
      }}
      // Under the row's label, past its icon
      className="group flex min-h-14 w-full items-center gap-3.5 py-2.5 pr-4 pl-[52px] text-left transition-colors not-disabled:hover:bg-hover disabled:opacity-50"
    >
      <Icon className="size-4 shrink-0 text-brand" strokeWidth={1.75} aria-hidden />
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        <span>{title}</span>
        <span className="text-sm text-muted-foreground">{desc}</span>
      </span>
      <ChevronRight className="size-4 shrink-0 text-muted-foreground transition-transform duration-200 group-hover:translate-x-0.5" />
    </button>
  );
  return (
    <div>
      <button
        type="button"
        aria-expanded={open}
        onClick={() => setOpen((o) => !o)}
        className="flex h-14 w-full items-center gap-3.5 px-4 text-left transition-colors hover:bg-hover"
      >
        <Plus className="size-5 shrink-0 text-brand" strokeWidth={1.75} aria-hidden />
        <span className="flex-1">{t("wallet.derive.cta")}</span>
        <motion.span animate={{ rotate: open ? 90 : 0 }} transition={SPRING} className="flex text-muted-foreground">
          <ChevronRight className="size-4" />
        </motion.span>
      </button>
      <AnimatePresence initial={false}>
        {open && (
          <motion.div
            key="kinds"
            initial={{ height: 0, opacity: 0 }}
            animate={{ height: "auto", opacity: 1 }}
            exit={{ height: 0, opacity: 0 }}
            transition={SPRING}
            className="overflow-hidden"
          >
            <div className="flex flex-col divide-y divide-border border-t border-border">
              {option(KeyRound, t("wallet.derive.native"), t("wallet.derive.nativeDesc"), onNative, busy)}
              {/* An offline signer holds standard keys only: a Virtual SPHINCS+ account's checks need the network */}
              {quantumSafe &&
                option(ShieldCheck, t("wallet.derive.pq"), t("wallet.derive.pqDesc"), onQuantumSafe, busy)}
            </div>
          </motion.div>
        )}
      </AnimatePresence>
    </div>
  );
}

/** AddRow is a way to add to a list: at a group's foot, or (leading on to a page) above the groups. */
function AddRow({
  icon: Icon,
  label,
  onClick,
  chevron,
}: {
  icon: typeof Plus;
  label: string;
  onClick: () => void;
  chevron?: boolean;
}) {
  return (
    <button
      type="button"
      onClick={onClick}
      className="group flex h-14 w-full items-center gap-3.5 px-4 text-left transition-colors hover:bg-hover"
    >
      <Icon className="size-5 shrink-0 text-brand" strokeWidth={1.75} aria-hidden />
      <span className="flex-1">{label}</span>
      {chevron && (
        <ChevronRight className="size-4 shrink-0 text-muted-foreground transition-transform duration-200 group-hover:translate-x-0.5" />
      )}
    </button>
  );
}

/** RowActions are a row's quieter actions, renaming and removing, shown as the row is pointed at. */
function RowActions({
  onRename,
  onRemove,
  removeLabel,
}: {
  onRename: () => void;
  /** None for an account that isn't removed by itself. */
  onRemove?: () => void;
  removeLabel: string;
}) {
  const t = useT();
  return (
    // Folded away until the row is pointed at, so the row's buttons sit at its
    // end; then it slides open, nudging them aside
    <span className="-mr-1 flex max-w-0 items-center overflow-hidden pl-0 opacity-0 transition-[max-width,opacity,padding] duration-200 ease-out group-focus-within:max-w-20 group-focus-within:pl-1 group-focus-within:opacity-100 group-hover:max-w-20 group-hover:pl-1 group-hover:opacity-100">
      <Tooltip content={t("wallet.accounts.rename")}>
        <button
          type="button"
          className="btn btn-ghost btn-sm btn-icon"
          onClick={onRename}
          aria-label={t("wallet.accounts.rename")}
        >
          <Pencil className="size-3.5" />
        </button>
      </Tooltip>
      {onRemove && (
        <Tooltip content={removeLabel}>
          <button
            type="button"
            className="btn btn-ghost btn-sm btn-icon text-critical-ink"
            onClick={onRemove}
            aria-label={removeLabel}
          >
            <Trash2 className="size-3.5" />
          </button>
        </Tooltip>
      )}
    </span>
  );
}

/** RenameForm edits a name in place: Enter saves, the cross cancels. */
function RenameForm({
  value,
  placeholder,
  onChange,
  onSave,
  onCancel,
}: {
  value: string;
  placeholder?: string;
  onChange: (v: string) => void;
  onSave: () => void;
  onCancel: () => void;
}) {
  const t = useT();
  return (
    <form
      className="flex items-center gap-1"
      onSubmit={(e) => {
        e.preventDefault();
        onSave();
      }}
    >
      <input
        className="input max-w-64"
        value={value}
        maxLength={64}
        onChange={(e) => onChange(e.target.value)}
        placeholder={placeholder}
        autoFocus
        aria-label={t("wallet.name")}
      />
      <button type="submit" className="btn btn-ghost btn-sm btn-icon" aria-label={t("common.save")}>
        <Check className="size-3.5" />
      </button>
      <button
        type="button"
        className="btn btn-ghost btn-sm btn-icon"
        aria-label={t("common.cancel")}
        onClick={onCancel}
      >
        <X className="size-3.5" />
      </button>
    </form>
  );
}

/** The auto-lock times on offer, in minutes; -1 for as long as the app runs. */
const AUTO_LOCK = [1, 5, 15, 30, 60, 240, -1];

/**
 * AutoLockRow picks how long the wallet stays unlocked with nothing done in
 * the app (backend/session.go), saved at once.
 */
function AutoLockRow() {
  const t = useT();
  const tn = useTn();
  const [minutes, setMinutes] = useState<number | null>(null);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    api
      .getConfig()
      // 0 is the default, 15 minutes
      .then((c) => setMinutes(c.autoLockMinutes || 15))
      .catch(() => {});
  }, []);

  const label = (m: number) =>
    m < 0
      ? t("wallet.autoLock.never")
      : m < 60
        ? tn("wallet.autoLock.minutes", m)
        : t(m === 60 ? "wallet.autoLock.hour" : "wallet.autoLock.hours", { n: m / 60 });
  const change = async (m: number) => {
    setMinutes(m);
    setError(null);
    try {
      const fresh = await api.getConfig();
      await api.updateConfig({ ...fresh, autoLockMinutes: m });
      window.dispatchEvent(new Event(CONFIG_UPDATED_EVENT));
    } catch (e) {
      setError(walletError(e, t));
    }
  };

  return (
    <div className="flex flex-col gap-3 p-5">
      <div className="flex items-center gap-3.5">
        <Timer className="size-5 shrink-0 text-brand" strokeWidth={1.75} aria-hidden />
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span>{t("wallet.autoLock")}</span>
          <span className="text-sm text-muted-foreground">{t("wallet.autoLockDesc")}</span>
        </div>
        {minutes !== null && (
          <Select
            value={minutes}
            // A time saved outside the menu (by hand in the config) shows too
            options={(AUTO_LOCK.includes(minutes) ? AUTO_LOCK : [...AUTO_LOCK, minutes]).map((m) => ({
              value: m,
              label: label(m),
            }))}
            onChange={change}
            size="sm"
            aria-label={t("wallet.autoLock")}
          />
        )}
      </div>
      {error && <Notice tone="critical">{error}</Notice>}
    </div>
  );
}
