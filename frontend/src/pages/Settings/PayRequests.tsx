import { useEffect, useState } from "react";
import { HandCoins, Loader2, Usb } from "lucide-react";
import { api, walletError, type GUIConfig, type InboxStatus, type WalletAccount } from "../../lib/api";
import { accountLabel, useWallet } from "../../lib/wallet";
import { useTorStatus } from "../../lib/torStatus";
import { useAgo, useT } from "../../i18n";
import { Rows } from "../../components/ui/Panel";
import { Notice } from "../../components/ui/bits";
import { Modal, ModalForm } from "../../components/ui/Modal";
import { Select } from "../../components/ui/Select";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { QuantumSafeBadge } from "../../components/ui/AccountParts";
import { DEVICE_NAME } from "../../components/hardware/Device";
import Toggle from "../../components/ui/Toggle";
import { Group, ListInput, Setting } from "./fields";

/** The relays used while none are set, as the backend's (backend/payrequests_nostr.go payDefaultRelays; a test keeps them alike). */
export const PAY_DEFAULT_RELAYS = ["wss://relay.damus.io", "wss://nos.lol", "wss://relay.primal.net"];

/** The most relays, as the backend takes them (backend/node.go maxPayRelays). */
const MAX_PAY_RELAYS = 8;

/** The proof-of-work a request must carry to reach the inboxes, in bits (§11.1, §15 q3): 20 unless chosen. */
const POW_CHOICES = ["16", "20", "24"] as const;

/** Whether text is a relay the backend takes: wss://, or ws:// to an onion service (payreq.ValidRelay). */
function payRelayURL(text: string): boolean {
  try {
    const u = new URL(text.trim());
    if (!u.host || u.username || u.password || u.hash) return false;
    return u.protocol === "wss:" || (u.protocol === "ws:" && u.hostname.toLowerCase().endsWith(".onion"));
  } catch {
    return false;
  }
}

/**
 * PayRequestsGroup is Settings' Payment requests (docs/payment-requests-spec.md
 * §13.2): the Nostr relays they go through, each account's inbox, and the
 * inboxes' rules (§11). The relays and rules are saved with the rest of
 * Settings; an inbox opens and closes at once, as it is signed then.
 */
export function PayRequestsGroup({ cfg, update }: { cfg: GUIConfig; update: (c: Partial<GUIConfig>) => void }) {
  const t = useT();
  const tor = useTorStatus();
  const { info } = useWallet();
  const [bad, setBad] = useState<"invalid" | "tooMany" | null>(null);
  const relays = cfg.payRelays ?? [];
  // Accounts that can have one: not watch-only, a quantum-safe one once activated
  const accounts = (info?.accounts ?? []).filter(
    (a) => !a.watchOnly && (a.kind !== "pq" || a.pq?.state === "deployed"),
  );
  return (
    <Group title={t("payreq.settings.title")} desc={t("payreq.settings.desc")}>
      <Rows>
        <Setting
          title={t("payreq.settings.relays")}
          desc={
            <>
              {t("payreq.settings.relaysDesc")}
              {bad && <span className="mt-1 block text-critical-ink">{t(`payreq.relays.${bad}`)}</span>}
              {/* Without Tor, a relay sees one address reading several inboxes (§12.1) */}
              {relays.length > 0 && !tor?.enabled && (
                <span className="mt-1 block text-warn-ink">{t("payreq.settings.noTor")}</span>
              )}
            </>
          }
        >
          <ListInput
            multiline
            width="w-72"
            value={cfg.payRelays ?? null}
            placeholder={PAY_DEFAULT_RELAYS.join("\n")}
            onChange={(v) => {
              const list = v ?? [];
              const why = !list.every(payRelayURL) ? "invalid" : list.length > MAX_PAY_RELAYS ? "tooMany" : null;
              setBad(why);
              if (!why) update({ payRelays: v });
            }}
          />
        </Setting>
        <Setting title={t("payreq.settings.pow")} desc={t("payreq.settings.powDesc")}>
          <Select<(typeof POW_CHOICES)[number]>
            className="w-44"
            aria-label={t("payreq.settings.pow")}
            value={String(cfg.payPow || 20) as (typeof POW_CHOICES)[number]}
            onChange={(v) => update({ payPow: v === "20" ? 0 : Number(v) })}
            options={POW_CHOICES.map((b) => ({ value: b, label: t(`payreq.settings.pow.${b}`) }))}
          />
        </Setting>
        <Setting title={t("payreq.settings.onlyContacts")} desc={t("payreq.settings.onlyContactsDesc")}>
          <Toggle
            checked={!!cfg.payOnlyContacts}
            onChange={(v) => update({ payOnlyContacts: v })}
            label={t("payreq.settings.onlyContacts")}
          />
        </Setting>
        <Setting title={t("payreq.settings.notifyContactsOnly")} desc={t("payreq.settings.notifyContactsOnlyDesc")}>
          <Toggle
            checked={!!cfg.payNotifyContactsOnly || !!cfg.payOnlyContacts}
            onChange={(v) => update({ payNotifyContactsOnly: v })}
            label={t("payreq.settings.notifyContactsOnly")}
            disabled={!!cfg.payOnlyContacts}
          />
        </Setting>
      </Rows>
      {accounts.length > 0 && (
        <Rows>
          {accounts.map((a) => (
            <InboxSwitch
              key={a.id}
              account={a}
              label={accountLabel(a, info?.accounts ?? [], t)}
              relays={relays.length}
            />
          ))}
        </Rows>
      )}
    </Group>
  );
}

/**
 * InboxSwitch is an account's payment inbox, on or off, and when it was
 * last announced. Either way is signed by the account (on its device, for
 * a hardware wallet's), so it asks first, saying what opening makes public.
 */
export function InboxSwitch({
  account,
  label,
  relays,
  onChange,
}: {
  account: WalletAccount;
  label: string;
  relays: number;
  /** After it opened or closed: Payments takes the account off its prompt. */
  onChange?: () => void;
}) {
  const t = useT();
  const ago = useAgo();
  const [status, setStatus] = useState<InboxStatus | null>(null);
  const [asking, setAsking] = useState<"open" | "close" | null>(null);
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
  const open = status?.state === "open";
  const desc = !status
    ? ""
    : open
      ? status.published
        ? t("payreq.inbox.announced", { when: ago(status.published) })
        : relays > 0
          ? t("payreq.inbox.announcing")
          : t("payreq.inbox.noRelays")
      : status.state === "closed"
        ? t("payreq.inbox.closed")
        : t("payreq.inbox.off");
  return (
    <>
      <Setting
        title={label}
        desc={
          <span className="flex items-center gap-1.5">
            <AddressAvatar address={account.address} size={14} />
            {desc}
            {account.kind === "pq" && <QuantumSafeBadge className="h-4 px-1.5 text-[10px]" />}
          </span>
        }
      >
        <Toggle
          checked={open}
          disabled={!status}
          onChange={(v) => setAsking(v ? "open" : "close")}
          label={t("payreq.inbox.switch", { account: label })}
        />
      </Setting>
      <InboxModal
        asking={asking}
        account={account}
        label={label}
        status={status}
        onClose={() => setAsking(null)}
        onDone={(s) => {
          setStatus(s);
          setAsking(null);
          onChange?.();
        }}
      />
    </>
  );
}

/**
 * InboxModal asks before an inbox opens or closes: what an announcement
 * makes public (§12.2), that a standard account's signature shows its
 * public key, and, for a quantum-safe account, that requests don't share
 * its quantum safety (§12.3). A hardware wallet's account is confirmed on
 * its device, twice to open (the key, then the statement).
 */
export function InboxModal({
  asking,
  account,
  label,
  status,
  onClose,
  onDone,
}: {
  asking: "open" | "close" | null;
  account: WalletAccount;
  label: string;
  status: InboxStatus | null;
  onClose: () => void;
  onDone: (s: InboxStatus) => void;
}) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => setError(null), [asking]);
  const opening = asking === "open";
  const device = account.hardware ? DEVICE_NAME[account.hardware] : null;
  const go = async () => {
    if (busy) return;
    setBusy(true);
    setError(null);
    try {
      onDone(opening ? await api.inboxOpen(account.id) : await api.inboxClose(account.id));
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      open={!!asking}
      onClose={onClose}
      title={opening ? t("payreq.inbox.openTitle") : t("payreq.inbox.closeTitle")}
      subtitle={label}
      icon={<HandCoins className="size-4" />}
    >
      {asking && (
        <ModalForm
          busy={busy && !device}
          busyLabel={t("payreq.inbox.signing")}
          onSubmit={go}
          footer={
            <>
              <button type="button" className="btn btn-secondary" onClick={onClose}>
                {t("common.cancel")}
              </button>
              <button type="submit" className="btn btn-primary" disabled={busy} autoFocus>
                {busy && <Loader2 className="size-3.5 animate-spin" />}
                {opening ? t("payreq.inbox.openCta") : t("payreq.inbox.closeCta")}
              </button>
            </>
          }
        >
          <p className="text-muted-foreground">{opening ? t("payreq.inbox.openDesc") : t("payreq.inbox.closeDesc")}</p>
          {opening && status?.exposes && <Notice tone="warn">{t("payreq.inbox.exposes")}</Notice>}
          {opening && account.kind === "pq" && <Notice tone="info">{t("payreq.inbox.notQuantumSafe")}</Notice>}
          {device && (
            <Notice tone="info" title={busy ? t("hardware.confirm.title", { device }) : undefined}>
              <span className="flex items-center gap-2">
                <Usb className="size-3.5 shrink-0" />
                {opening ? t("payreq.inbox.deviceOpen", { device }) : t("payreq.inbox.deviceClose", { device })}
              </span>
            </Notice>
          )}
          {error && <Notice tone="critical">{error}</Notice>}
        </ModalForm>
      )}
    </Modal>
  );
}
