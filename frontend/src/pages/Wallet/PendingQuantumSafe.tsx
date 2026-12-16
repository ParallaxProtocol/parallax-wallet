import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { motion } from "motion/react";
import { Ban, HelpCircle, Loader2, Zap } from "lucide-react";
import {
  api,
  BackendError,
  walletError,
  type PQCancelQuote,
  type PQIntent,
  type PQQueued,
  type ReplaceKind,
  type WalletAccount,
} from "../../lib/api";
import { formatFeeLax, formatInt, formatLax } from "../../lib/format";
import { useNode } from "../../lib/live";
import { useStagger } from "../../lib/motion";
import { useT } from "../../i18n";
import { Notice } from "../../components/ui/bits";
import { Modal, ModalForm } from "../../components/ui/Modal";
import { Panel, Section } from "../../components/ui/Panel";
import { IconBadge } from "../../components/ui/IconBadge";
import { Tooltip } from "../../components/ui/Tooltip";
import { useSettingsSheet } from "../../lib/settingsSheet";
import { useRelaysSet } from "../../lib/relays";
import { FundReserveModal } from "./FundReserve";
import { usePQAccount } from "../../lib/pqAccount";
import { ActivityInspector, ActivityRow, useTxDetails, type Activity } from "./Activity";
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
    pq: { calls: [{ to: q.to, valueWei: q.valueWei }], queued: true, stuck: q.stuck },
  };
}

/**
 * PQPendingSection is a quantum-safe account's Pending section, as a
 * standard account's: its payment waiting for a block, which can be sped
 * up within what it was signed for or a cancel tried, and those queued
 * behind it, which go out together with the next and come off at once.
 * Read again with each block.
 */
export function PQPendingSection({ account, now }: { account: WalletAccount; now: number }) {
  const t = useT();
  const stagger = useStagger();
  const head = useNode()?.currentBlock ?? 0;
  const [intents, setIntents] = useState<PQIntent[]>([]);
  const [queue, setQueue] = useState<PQQueued[]>([]);
  const [error, setError] = useState<string | null>(null);
  const [target, setTarget] = useState<{ intent: PQIntent; kind: ReplaceKind } | null>(null);
  // Queued payments being taken off, by their id: each one's button waits
  const [removing, setRemoving] = useState<Set<string>>(new Set());

  // Only the newest read counts: one for an account no longer shown, or
  // overtaken by a later one, is dropped
  const reads = useRef(0);
  const load = useCallback(async () => {
    const at = ++reads.current;
    try {
      const r = await api.pqIntents(account.id);
      if (at !== reads.current) return;
      setIntents(r.intents.filter((p) => p.state === "pending"));
      setQueue(r.queue);
      setError(null);
    } catch (e) {
      if (at === reads.current) setError(walletError(e, t));
    }
  }, [account.id, t]);
  useEffect(
    () => () => {
      reads.current++;
    },
    [account.id],
  );

  const unqueue = async (id: string) => {
    if (removing.has(id)) return;
    setRemoving((s) => new Set(s).add(id));
    let gone = true;
    try {
      await api.pqUnqueue(account.id, id);
    } catch (e) {
      // Already gone (taken off, or sent with the one before it) is what was asked
      gone = e instanceof BackendError && e.code === "pq.err.unknownQueue";
      if (!gone) setError(walletError(e, t));
    }
    if (gone) await load();
    setRemoving((s) => {
      const next = new Set(s);
      next.delete(id);
      return next;
    });
  };

  useEffect(() => {
    load();
  }, [load, head]);

  const rows = useMemo(() => [...intents.map(intentRow), ...queue.map(queuedRow)], [intents, queue]);
  const { opened, setOpened, details, toggle } = useTxDetails(rows);
  const openedRow = rows.find((a) => a.key === opened) ?? null;
  // Nothing can send the queue: no relay service, and a fee reserve that can't pay it
  const noRoute = queue.some((q) => q.stuck === "noRoute");
  const relays = useRelaysSet();
  const { openAt } = useSettingsSheet();
  const [funding, setFunding] = useState(false);
  // What can be done then: fund its fee reserve, unless it's set aside (trusted
  // again on the card) or a transfer to it is on its way (nothing but wait), or
  // that transfer was cancelled (funded again once the cancel is final; a relay
  // service added meanwhile)
  const { account: pq, reload: reloadPQ } = usePQAccount(account.id);
  const canFund = !pq?.drained && !pq?.reserveFunding;
  // or held behind a gap in its payer's transactions (likewise not waited for)
  const held = !!pq?.reserveFunding && !!pq?.reserveHeld;
  const cancelling = !!pq?.reserveFunding && (!!pq?.reserveCancelling || held);
  const coming = !!pq?.reserveFunding && !cancelling;

  if (rows.length === 0 && !error) return null;
  return (
    <>
      <Section title={t("wallet.pending")} count={rows.length}>
        {error && <Notice tone="critical">{error}</Notice>}
        {noRoute && coming && <Notice tone="info">{t("pq.fund.comingDesc")}</Notice>}
        {noRoute && !coming && (
          <Notice
            tone="warn"
            action={
              <span className="flex flex-wrap gap-2">
                {relays === false && (
                  <button
                    type="button"
                    className={`btn ${canFund ? "btn-flat" : "btn-tinted"}`}
                    onClick={() => openAt("general")}
                  >
                    {t("pq.relays.title")}
                  </button>
                )}
                {canFund && (
                  <button type="button" className="btn btn-tinted" onClick={() => setFunding(true)}>
                    {t("pq.fund.open")}
                  </button>
                )}
              </span>
            }
          >
            {pq?.drained
              ? t("pq.payments.drainedNoRoute")
              : cancelling
                ? `${t(held ? "pq.fund.heldDesc" : "pq.fund.cancelledDesc")} ${t("pq.fund.cancelledNoRelay")}`
                : t("pq.payments.noRouteNotice")}
          </Notice>
        )}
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
                  head={head}
                  now={now}
                  onRemove={() => unqueue(q.id)}
                  removing={removing.has(q.id)}
                />
              );
            })}
          </motion.ul>
        </Panel>
      </Section>
      <ActivityInspector
        a={openedRow}
        details={openedRow?.hash ? details[openedRow.hash] : undefined}
        head={head}
        onClose={() => setOpened(null)}
      />
      <FundReserveModal
        id={account.id}
        open={funding}
        onClose={() => setFunding(false)}
        onDone={() => {
          setFunding(false);
          load();
          reloadPQ();
        }}
      />
      <PQReplaceModal
        account={account}
        target={target}
        // A cancel nothing can send: its fee reserve funded from here, the dialog giving way to it
        reserve={pq?.drained ? "drained" : held ? "held" : cancelling ? "cancelling" : coming ? "coming" : "fund"}
        onFund={() => {
          setTarget(null);
          setFunding(true);
        }}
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
 * after it the account can't send until the cancel is final. A cancel
 * is priced as it opens, by the way it would go out (its fee reserve, or
 * a relay service), and can't be tried until it is, nor when the account
 * can't pay it; nothing able to send it, the way to add a relay service,
 * and to fund the fee reserve when it can be. "Keep waiting" is the
 * default.
 */
function PQReplaceModal({
  account,
  target,
  reserve,
  onFund,
  onClose,
  onDone,
}: {
  account: WalletAccount;
  target: { intent: PQIntent; kind: ReplaceKind } | null;
  /**
   * What its fee reserve allows when nothing can send a cancel: funding it
   * (onFund), or not while it's set aside, a transfer to it is on its way,
   * or that transfer was cancelled and the cancel isn't final yet.
   */
  reserve: "fund" | "drained" | "coming" | "cancelling" | "held";
  onFund: () => void;
  onClose: () => void;
  onDone: () => void;
}) {
  const t = useT();
  const { time } = useFinality();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [quote, setQuote] = useState<PQCancelQuote | null>(null);
  const [tries, setTries] = useState(0);
  const { openAt } = useSettingsSheet();
  const cancel = target?.kind === "cancel";
  const canSpeedUp = !!target?.intent.canSpeedUp;
  // A cancel's price, read as it opens, and again when asked
  useEffect(() => {
    setError(null);
    setQuote(null);
    if (!target || target.kind !== "cancel") return;
    let alive = true;
    api
      .pqCancelQuote(account.id, target.intent.nonce)
      .then((q) => alive && setQuote(q))
      .catch((e: unknown) => alive && setError(walletError(e, t)));
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [target, account.id, tries]);
  const canCancel = !!quote && quote.sufficient && !quote.noRoute;

  const go = async () => {
    if (!target || busy || (cancel ? !canCancel : !canSpeedUp)) return;
    setBusy(true);
    setError(null);
    try {
      // A cancel is bound to the most it was shown to cost, never more
      if (cancel) await api.pqCancel(account.id, target.intent.nonce, quote?.maxFeeWei ?? "");
      else await api.pqSpeedUp(account.id, target.intent.nonce);
      onDone();
    } catch (e) {
      setError(walletError(e, t));
      // Dearer than shown: the new price beside the error, to cancel at it
      if (cancel && e instanceof BackendError && e.code === "pq.err.priceChanged") {
        await api.pqCancelQuote(account.id, target.intent.nonce).then(setQuote, () => {});
      }
    } finally {
      setBusy(false);
    }
  };
  const relays = () => {
    onClose();
    openAt("general");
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
          // Waiting is the default, Enter's too: a cancel holds the account's sending until it's final.
          // In the app's order, as a removal's: staying as it is, then the step taken, in red
          onSubmit={cancel ? onClose : go}
          footer={
            cancel ? (
              <>
                <button type="submit" className="btn btn-secondary" data-autofocus>
                  {t("pq.payments.keepWaiting")}
                </button>
                <button type="button" className="btn btn-danger" disabled={busy || !canCancel} onClick={go}>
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
          {/* Keep waiting is there at once, the default; Try to cancel waits for the price */}
          {cancel && !quote && !error && (
            <span className="flex items-center gap-2 text-sm text-muted-foreground">
              <Loader2 className="size-3.5 animate-spin" />
              {t("pq.quote.loading")}
            </span>
          )}
          {cancel && quote && (
            <>
              <dl className="space-y-2 rounded-xl bg-muted px-4 py-3 text-sm tabular-nums">
                <QuoteRow label={t("wallet.review.fee")}>
                  {t("pq.review.fee", {
                    max: formatFeeLax(quote.maxFeeWei),
                    typical: formatFeeLax(quote.typicalFeeWei),
                  })}
                </QuoteRow>
                {quote.relayed && <QuoteRow label={t("pq.review.route")}>{t("pq.review.relayed")}</QuoteRow>}
              </dl>
              {quote.noRoute ? (
                reserve === "coming" ? (
                  <Notice tone="info">{t("pq.fund.comingCancel")}</Notice>
                ) : (
                  <Notice
                    tone="critical"
                    action={
                      <span className="flex flex-wrap gap-2">
                        <button
                          type="button"
                          className={`btn ${reserve === "fund" ? "btn-flat" : "btn-tinted"}`}
                          onClick={relays}
                        >
                          {t("pq.relays.title")}
                        </button>
                        {reserve === "fund" && (
                          <button type="button" className="btn btn-tinted" onClick={onFund}>
                            {t("pq.fund.open")}
                          </button>
                        )}
                      </span>
                    }
                  >
                    {reserve === "drained"
                      ? t("pq.send.drainedNoRoute")
                      : reserve === "cancelling" || reserve === "held"
                        ? `${t(reserve === "held" ? "pq.fund.heldDesc" : "pq.fund.cancelledDesc")} ${t("pq.fund.cancelledNoRelay")}`
                        : t("pq.err.feeReserve")}
                  </Notice>
                )
              ) : (
                !quote.sufficient && <Notice tone="critical">{t("wallet.err.insufficient")}</Notice>
              )}
            </>
          )}
          {!cancel && !canSpeedUp && (
            <Notice tone="info">{t(target?.intent.bumpReserve ? "pq.err.bumpReserve" : "pq.err.bumpTooHigh")}</Notice>
          )}
          {/* Its price couldn't be read: the way to read it again */}
          {error && (
            <Notice
              tone="critical"
              action={
                cancel &&
                !quote && (
                  <button type="button" className="btn btn-tinted" onClick={() => setTries((n) => n + 1)}>
                    {t("pq.create.retry")}
                  </button>
                )
              }
            >
              {error}
            </Notice>
          )}
        </ModalForm>
      )}
    </Modal>
  );
}

function QuoteRow({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex items-baseline justify-between gap-3">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="text-right">{children}</dd>
    </div>
  );
}

/**
 * PQOtherIncoming is LAX a quantum-safe account holds that no event of its
 * shows arriving (paid before the account existed, or by a contract's
 * SELFDESTRUCT): its balance against its history (docs/virtual-sphincsplus-spec.md
 * §19.2), once the history is read in full. Nothing when there's none.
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
