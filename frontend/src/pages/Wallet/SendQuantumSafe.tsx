import { useEffect, useState } from "react";
import { ArrowLeft, Clock, ListPlus, Loader2, OctagonAlert, Send as SendIcon } from "lucide-react";
import { api, BackendError, walletError, type PQQuote, type PQSendResult, type WalletAccount } from "../../lib/api";
import { formatUnits } from "../../lib/format";
import { useT } from "../../i18n";
import { Property, Rows } from "../../components/ui/Panel";
import { CardRow, CardRows } from "../../components/ui/CardRow";
import { GlowCard } from "../../components/ui/GlowCard";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { ReviewAmount, ReviewRecipient, SentHash, SentLayout, SentTo } from "./Send";
import { useFinality } from "../../lib/finality";
import { useSettingsSheet } from "../../lib/settingsSheet";
import { FundReserveModal } from "./FundReserve";
import { useNode } from "../../lib/live";
import { usePQAccount } from "../../lib/pqAccount";

const LAX_DECIMALS = 18;
const lax = (wei: string) => formatUnits(wei, LAX_DECIMALS);
/** How often a review held for a refused payment is priced again: the wallet often knows within seconds. */
const REFUSED_POLL_MS = 5000;

/**
 * PQReview is the Send page's review of a payment from a quantum-safe
 * account, made in its own way: an intent (PQ-ACCOUNT-SPEC.md §8).
 */
export type PQReview = { from: WalletAccount; to: string; valueWei: string; quote: PQQuote };

/** PQDone is what a PQReview sent: the payment, or one queued behind the one waiting. */
export type PQDone = { to: string; valueWei: string; result: PQSendResult };

/**
 * PQReviewStep reviews a payment from a quantum-safe account as the
 * standard review is laid out: what leaves the account, large, and exactly
 * where it goes; across the card's foot what to know before it goes (not
 * enough to cover it, a payment it waits behind, when it's final); then
 * from where and what it costs, and Back or send. While nothing can send
 * it, it's priced again with each block: a fee reserve funded meanwhile
 * sends it. What can be done then follows the account: fund its fee
 * reserve, or, set aside, trust it again on its Overview; a transfer to
 * the reserve on its way, nothing but wait for it.
 */
export function PQReviewStep({
  review,
  label,
  onBack,
  onDone,
}: {
  review: PQReview;
  /** The sending account's name. */
  label: string;
  onBack: () => void;
  onDone: (d: PQDone) => void;
}) {
  const t = useT();
  const { time } = useFinality();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // Refused for want of a relay service: the way to add one goes with it,
  // and, for want of a fee reserve that can pay it, the way to fund that
  const [needsRelay, setNeedsRelay] = useState(false);
  const [needsReserve, setNeedsReserve] = useState(false);
  const [funding, setFunding] = useState(false);
  // What's reviewed: priced again, beside the error, when the fee went up
  // since (the send is bound to the fee shown, never more)
  const [quote, setQuote] = useState(review.quote);
  const queues = quote.queued || quote.blocked;
  // A payment relay services refused may still be made: nothing more goes out until the wallet knows
  const refused = !!quote.refusedMayRun;
  const canGo = quote.sufficient && !quote.noRoute && !refused;
  // Whether its fee reserve is set aside, or a transfer to it on its way, or that transfer
  // cancelled (not to wait for, nor funded again until the cancel is final): what's offered
  // when nothing can send it
  const { account: pq, reload } = usePQAccount(review.from.id);
  const drained = !!pq?.drained;
  // A transfer held behind a gap in its payer's transactions is, like a cancelled one, not
  // waited for, and the reserve isn't funded again meanwhile
  const held = !!pq?.reserveFunding && !!pq?.reserveHeld;
  const cancelling = !!pq?.reserveFunding && (!!pq?.reserveCancelling || held);
  const coming = !!pq?.reserveFunding && !cancelling;
  // Nothing can send it: priced again with each block, as a transfer to its fee reserve lands;
  // held for a refused payment: with each block too, and every few seconds, as that's soon known
  const head = useNode()?.currentBlock ?? 0;
  const noRoute = quote.noRoute;
  useEffect(() => {
    if (!noRoute && !refused) return;
    let alive = true;
    const price = () =>
      api.pqQuote(review.from.id, review.to, review.valueWei).then(
        (q) => alive && setQuote(q),
        () => {},
      );
    price();
    const timer = refused ? setInterval(price, REFUSED_POLL_MS) : undefined;
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [noRoute, refused, head, review.from.id, review.to, review.valueWei]);

  // Why nothing can send it, as its fee reserve stands
  const noRouteDesc = drained
    ? t("pq.send.drainedNoRoute")
    : cancelling
      ? `${t(held ? "pq.fund.heldDesc" : "pq.fund.cancelledDesc")} ${t("pq.fund.cancelledNoRelay")}`
      : t("pq.err.feeReserve");

  const send = async () => {
    if (busy || !canGo) return;
    setBusy(true);
    setError(null);
    setNeedsRelay(false);
    setNeedsReserve(false);
    try {
      const result = await api.pqSend(review.from.id, review.to, review.valueWei, quote.maxFeeWei);
      onDone({ to: review.to, valueWei: review.valueWei, result });
    } catch (e) {
      const code = e instanceof BackendError ? e.code : undefined;
      // Held for a refused payment: not a failure to show, the review's own row says it waits, and
      // clears once the wallet knows
      if (code !== "pq.err.refusedMayHaveRun") setError(walletError(e, t));
      setNeedsRelay(code === "pq.err.feeReserve" || code === "pq.err.noRelayerNow");
      setNeedsReserve(code === "pq.err.feeReserve");
      // Read again: what's offered follows whether the reserve is set aside, or a transfer to it on its way
      if (code === "pq.err.feeReserve") reload();
      // Held for a refused payment since it was priced: priced again, the review says so and waits
      if (code === "pq.err.priceChanged" || code === "pq.err.refusedMayHaveRun") {
        await api.pqQuote(review.from.id, review.to, review.valueWei).then(setQuote, () => {});
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-5">
      <GlowCard>
        <div className="flex flex-col items-center gap-5 py-2 text-center">
          <ReviewAmount valueWei={review.valueWei} />
          <ReviewRecipient address={review.to} />
        </div>
        <CardRows className="mt-4">
          {!quote.sufficient && (
            <CardRow
              tone="critical"
              icon={OctagonAlert}
              title={t("wallet.review.insufficientTitle")}
              desc={t("pq.send.needFees")}
            />
          )}
          {/* Neither its fee reserve nor a relay service can send it: a transfer to the reserve on
              its way to wait for; else the way to add a relay service, and to fund the reserve
              unless it's set aside (trusted again on the account's Overview) or a transfer to it
              was cancelled (funded again once the cancel is final) */}
          {quote.noRoute && !error && coming && (
            <CardRow tone="info" icon={Clock} title={t("pq.fund.comingTitle")} desc={t("pq.fund.comingDesc")} />
          )}
          {quote.noRoute && !error && !coming && (
            <CardRow
              tone="critical"
              icon={OctagonAlert}
              title={t("pq.send.noRouteTitle")}
              desc={noRouteDesc}
              action={<RouteActions relays onFund={drained || cancelling ? undefined : () => setFunding(true)} />}
            />
          )}
          {/* A payment relay services refused may still be made: not signed or queued until that's known */}
          {refused && !error && <CardRow tone="info" icon={Clock} desc={t("pq.send.refusedMayRun")} />}
          {quote.blocked && !refused && <CardRow tone="info" icon={Clock} desc={t("pq.send.blocked", { time })} />}
          {quote.queued && !quote.blocked && !refused && (
            <CardRow tone="info" icon={ListPlus} desc={t("pq.send.willQueue")} />
          )}
          {/* When it goes out: the next block, or after what it waits behind, as the row above says; not when it can't */}
          {canGo && (
            <CardRow
              tone="info"
              icon={Clock}
              desc={queues ? t("pq.send.timingQueued", { time }) : t("pq.send.timing", { time })}
            />
          )}
          {/* Refused for want of a fee reserve that can pay it, said as the account stands: set
              aside, or a transfer to it on its way (since it was priced), with nothing but to wait */}
          {error && needsReserve && coming && !drained && (
            <CardRow tone="info" icon={Clock} title={t("pq.fund.comingTitle")} desc={t("pq.fund.comingDesc")} />
          )}
          {error && !(needsReserve && coming && !drained) && (
            <CardRow
              tone="critical"
              icon={OctagonAlert}
              title={t("wallet.review.sendFailed")}
              desc={needsReserve && (drained || cancelling) ? noRouteDesc : error}
              action={
                (needsRelay || needsReserve) && (
                  <RouteActions
                    relays={needsRelay}
                    onFund={needsReserve && !drained && !coming && !cancelling ? () => setFunding(true) : undefined}
                  />
                )
              }
            />
          )}
        </CardRows>
      </GlowCard>
      <FundReserveModal
        id={review.from.id}
        open={funding}
        onClose={() => setFunding(false)}
        onDone={() => {
          setFunding(false);
          setError(null);
          setNeedsRelay(false);
          setNeedsReserve(false);
          // Priced again: funded, its reserve may send it now; else the transfer shows on its way
          reload();
          api.pqQuote(review.from.id, review.to, review.valueWei).then(setQuote, () => {});
        }}
      />

      <Rows as="dl">
        <Property label={t("wallet.send.from")}>
          <AddressAvatar address={review.from.address} size={20} />
          <span className="truncate">{label}</span>
        </Property>
        <Property label={t("wallet.review.fee")}>
          {t("pq.review.fee", { max: lax(quote.maxFeeWei), typical: lax(quote.typicalFeeWei) })}
        </Property>
        {/* Its fee reserve can't send it: a relay service does, its fee in the above */}
        {quote.relayed && <Property label={t("pq.review.route")}>{t("pq.review.relayed")}</Property>}
        {quote.topUpWei && (
          <Property label={t("pq.review.reserve")}>
            {t("pq.review.reserveValue", { amount: lax(quote.topUpWei) })}
          </Property>
        )}
      </Rows>

      <form
        className="flex justify-center gap-3"
        onSubmit={(e) => {
          e.preventDefault();
          send();
        }}
      >
        <button type="button" className="btn btn-secondary btn-lg min-w-36" onClick={onBack} disabled={busy}>
          <ArrowLeft className="size-4" />
          {t("common.back")}
        </button>
        <button type="submit" className="btn btn-primary btn-lg min-w-56" disabled={busy || !canGo} autoFocus>
          {busy ? (
            <Loader2 className="size-4 animate-spin" />
          ) : queues ? (
            <ListPlus className="size-4" />
          ) : (
            <SendIcon className="size-4" />
          )}
          {busy ? t("pq.send.signing") : queues ? t("pq.send.addToQueue") : t("wallet.review.cta")}
        </button>
      </form>
    </div>
  );
}

/**
 * RouteActions are what can be done for a payment neither its fee reserve
 * nor a relay service can send: add a relay service (Settings › General),
 * or fund the fee reserve from a standard account.
 */
function RouteActions({ relays, onFund }: { relays?: boolean; onFund?: () => void }) {
  const t = useT();
  const { openAt } = useSettingsSheet();
  return (
    <span className="flex shrink-0 flex-wrap justify-end gap-2">
      {relays && (
        <button
          type="button"
          className={`btn ${onFund ? "btn-flat" : "btn-tinted"} shrink-0`}
          onClick={() => openAt("general")}
        >
          {t("pq.relays.title")}
        </button>
      )}
      {onFund && (
        <button type="button" className="btn btn-tinted shrink-0" onClick={onFund}>
          {t("pq.fund.open")}
        </button>
      )}
    </span>
  );
}

/**
 * PQSentStep confirms a payment from a quantum-safe account, as the
 * standard Sent step does: on its way, and when it's final; or queued
 * behind the payment waiting.
 */
export function PQSentStep({ done }: { done: PQDone }) {
  const t = useT();
  const { time } = useFinality();
  const queued = done.result.queued;
  // Kept, then cut off as it went out: it may be out, and shows as waiting: never to be sent again
  const unsure = !queued && !!done.result.unsure;
  return (
    <SentLayout
      title={queued ? t("pq.sent.queuedTitle") : unsure ? t("pq.sent.unsureTitle") : t("wallet.sent.title")}
      desc={
        queued
          ? t("pq.send.queuedDone")
          : unsure
            ? t("pq.sent.unsureDesc")
            : t("wallet.sent.desc", { amount: lax(done.valueWei) })
      }
      wait={queued || unsure ? t("pq.send.timingQueued", { time }) : t("pq.sent.wait", { time })}
    >
      <Rows as="dl" className="w-full text-left">
        <SentTo address={done.to} />
        {done.result.hash && <SentHash hash={done.result.hash} />}
      </Rows>
    </SentLayout>
  );
}
