import { useCallback, useEffect, useMemo, useState } from "react";
import { motion } from "motion/react";
import { Ban, HelpCircle, Loader2, Zap } from "lucide-react";
import { api, walletError, type PQIntent, type PQQueued, type ReplaceKind, type WalletAccount } from "../../lib/api";
import { formatInt, formatLax } from "../../lib/format";
import { useNode } from "../../lib/live";
import { useStagger } from "../../lib/motion";
import { useT } from "../../i18n";
import { Notice } from "../../components/ui/bits";
import { Modal, ModalForm } from "../../components/ui/Modal";
import { Panel, Section } from "../../components/ui/Panel";
import { IconBadge } from "../../components/ui/IconBadge";
import { Tooltip } from "../../components/ui/Tooltip";
import { ActivityRow, useTxDetails, type Activity } from "./Activity";
import { useFinality } from "../../lib/finality";

/** intentRow is a payment waiting for its block, as a row of the account's. */
function intentRow(p: PQIntent): Activity {
  const total = p.calls.reduce((s, c) => s + BigInt(c.valueWei), 0n);
  return {
    key: `intent:${p.nonce}`,
    kind: "out",
    cancel: p.cancel,
    pending: true,
    failed: false,
    block: 0,
    index: 0,
    time: 0,
    amountWei: total.toString(),
    other: p.calls[0]?.to ?? "",
    hash: p.txHash ?? "",
    pq: {
      calls: p.calls.map((c) => ({ to: c.to, valueWei: c.valueWei })),
      cancelling: p.cancelling,
      nonce: p.nonce,
    },
  };
}

/** queuedRow is a payment queued behind the one waiting: unsigned, it goes out with the next. */
function queuedRow(q: PQQueued): Activity {
  return {
    key: `queue:${q.id}`,
    kind: "out",
    cancel: false,
    pending: true,
    failed: false,
    block: 0,
    index: 0,
    time: 0,
    amountWei: q.valueWei,
    other: q.to,
    hash: "",
    pq: { calls: [{ to: q.to, valueWei: q.valueWei }], queued: true },
  };
}

/**
 * PQPendingSection is a quantum-safe account's Pending section, as a
 * standard account's: its payment waiting for a block, which can be sped
 * up within what it was signed for or a cancel tried, and those queued
 * behind it, which go out together with the next and come off at once
 * (implementation plan §4.6). Read again with each block.
 */
export function PQPendingSection({ account, now }: { account: WalletAccount; now: number }) {
  const t = useT();
  const stagger = useStagger();
  const head = useNode()?.currentBlock ?? 0;
  const [intents, setIntents] = useState<PQIntent[]>([]);
  const [queue, setQueue] = useState<PQQueued[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [target, setTarget] = useState<{ intent: PQIntent; kind: ReplaceKind } | null>(null);

  const load = useCallback(async () => {
    try {
      const r = await api.pqIntents(account.id);
      setIntents(r.intents.filter((p) => p.state === "pending"));
      setQueue(r.queue);
      setError(null);
    } catch (e) {
      setError(walletError(e, t));
    }
  }, [account.id, t]);

  useEffect(() => {
    load();
  }, [load, head]);

  const rows = useMemo(() => [...intents.map(intentRow), ...queue.map(queuedRow)], [intents, queue]);
  const { opened, details, toggle } = useTxDetails(rows);

  if (rows.length === 0 && !error) return null;
  return (
    <>
      <Section title={t("wallet.pending")} count={rows.length}>
        {error && <Notice tone="critical">{error}</Notice>}
        <Panel className="overflow-hidden">
          <motion.ul {...stagger} className="flex flex-col divide-y divide-border">
            {intents.map((p) => {
              const a = intentRow(p);
              return (
                <ActivityRow
                  key={a.key}
                  a={a}
                  opened={opened === a.key}
                  onToggle={toggle}
                  details={details[a.hash]}
                  head={head}
                  now={now}
                  // A cancel on its way leaves nothing more to do
                  onReplace={p.cancelling || p.cancel ? undefined : (kind) => setTarget({ intent: p, kind })}
                />
              );
            })}
            {queue.map((q) => {
              const a = queuedRow(q);
              return (
                <ActivityRow
                  key={a.key}
                  a={a}
                  opened={opened === a.key}
                  onToggle={toggle}
                  details={undefined}
                  head={head}
                  now={now}
                  onRemove={() =>
                    api.pqUnqueue(account.id, q.id).then(load, (e: unknown) => setError(walletError(e, t)))
                  }
                />
              );
            })}
          </motion.ul>
        </Panel>
      </Section>
      <PQReplaceModal
        account={account}
        target={target}
        onClose={() => setTarget(null)}
        onDone={() => {
          setTarget(null);
          load();
        }}
      />
    </>
  );
}

/**
 * PQReplaceModal speeds up a quantum-safe account's payment waiting for its
 * block, paying more within the fee it was signed for, or tries to cancel
 * it: a cancel goes in its place, and works only if it's in a block first;
 * after it the account can't send until the cancel is final. "Keep
 * waiting" is the default.
 */
function PQReplaceModal({
  account,
  target,
  onClose,
  onDone,
}: {
  account: WalletAccount;
  target: { intent: PQIntent; kind: ReplaceKind } | null;
  onClose: () => void;
  onDone: () => void;
}) {
  const t = useT();
  const { time } = useFinality();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => setError(null), [target]);
  const cancel = target?.kind === "cancel";
  const canSpeedUp = !!target?.intent.canSpeedUp;

  const go = async () => {
    if (!target || busy || (!cancel && !canSpeedUp)) return;
    setBusy(true);
    setError(null);
    try {
      if (cancel) await api.pqCancel(account.id, target.intent.nonce);
      else await api.pqSpeedUp(account.id, target.intent.nonce);
      onDone();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal
      open={!!target}
      onClose={onClose}
      title={cancel ? t("pq.payments.cancelTitle") : t("wallet.replace.speedUpTitle")}
      subtitle={target ? t("offline.pending.nonce", { n: formatInt(target.intent.nonce) }) : undefined}
      icon={cancel ? <Ban className="size-4" /> : <Zap className="size-4" />}
    >
      {target && (
        <ModalForm
          busy={busy}
          // Waiting is the default, Enter's too: a cancel holds the account's sending until it's final
          onSubmit={cancel ? onClose : go}
          footer={
            cancel ? (
              <>
                <button type="submit" className="btn btn-primary" data-autofocus>
                  {t("pq.payments.keepWaiting")}
                </button>
                <button type="button" className="btn btn-secondary" disabled={busy} onClick={go}>
                  {busy && <Loader2 className="size-3.5 animate-spin" />}
                  {t("pq.payments.tryCancel")}
                </button>
              </>
            ) : (
              <>
                <button type="button" className="btn btn-secondary" onClick={onClose}>
                  {t("common.back")}
                </button>
                <button type="submit" className="btn btn-primary" disabled={busy || !canSpeedUp} autoFocus>
                  {busy && <Loader2 className="size-3.5 animate-spin" />}
                  {t("wallet.replace.speedUpCta")}
                </button>
              </>
            )
          }
        >
          <p className="text-muted-foreground">
            {cancel
              ? t("pq.payments.cancelBody", { time })
              : t("pq.payments.speedUpTip", { amount: formatLax(target.intent.maxFeeWei ?? "0", 18) })}
          </p>
          {!cancel && !canSpeedUp && (
            <Notice tone="info">{t(target?.intent.bumpReserve ? "pq.err.bumpReserve" : "pq.err.bumpTooHigh")}</Notice>
          )}
          {error && <Notice tone="critical">{error}</Notice>}
        </ModalForm>
      )}
    </Modal>
  );
}

/**
 * PQOtherIncoming is LAX a quantum-safe account holds that no event of its
 * shows arriving (paid before the account existed, or by a contract's
 * SELFDESTRUCT): its balance against its history (PQ-ACCOUNT-SPEC.md
 * §10.2), once the history is read in full. Nothing when there's none.
 */
export function PQOtherIncoming({ account }: { account: WalletAccount }) {
  const t = useT();
  const head = useNode()?.currentBlock ?? 0;
  const [other, setOther] = useState("");
  useEffect(() => {
    let alive = true;
    api.pqReconcile(account.id).then(
      (r) => alive && setOther(r.complete && BigInt(r.otherWei) > 0n ? r.otherWei : ""),
      () => alive && setOther(""),
    );
    return () => {
      alive = false;
    };
  }, [account.id, head]);
  if (!other) return null;
  return (
    <Panel className="flex items-center gap-3.5 px-4 py-3">
      <IconBadge icon={HelpCircle} tone="good" />
      <span className="flex min-w-0 flex-1 items-center gap-1.5 font-medium">
        {t("pq.activity.other")}
        <Tooltip content={t("pq.activity.otherTip")}>
          <HelpCircle className="size-3.5 text-muted-foreground" aria-label={t("pq.activity.otherTip")} />
        </Tooltip>
      </span>
      <span className="font-semibold text-good-ink tabular-nums">
        +{formatLax(other, 6)} <span className="font-normal text-muted-foreground">LAX</span>
      </span>
    </Panel>
  );
}
