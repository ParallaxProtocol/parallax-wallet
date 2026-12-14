import { useState } from "react";
import { ArrowLeft, Clock, ListPlus, Loader2, OctagonAlert, Send as SendIcon } from "lucide-react";
import { api, walletError, type PQQuote, type PQSendResult, type WalletAccount } from "../../lib/api";
import { formatUnits } from "../../lib/format";
import { useT } from "../../i18n";
import { Property, Rows } from "../../components/ui/Panel";
import { CardRow, CardRows } from "../../components/ui/CardRow";
import { GlowCard } from "../../components/ui/GlowCard";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { ReviewAmount, ReviewRecipient, SentHash, SentLayout, SentTo } from "./Send";
import { useFinality } from "../../lib/finality";

const LAX_DECIMALS = 18;
const lax = (wei: string) => formatUnits(wei, LAX_DECIMALS);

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
 * from where and what it costs, and Back or send.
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
  const { quote } = review;
  const queues = quote.queued || quote.blocked;

  const send = async () => {
    if (busy || !quote.sufficient) return;
    setBusy(true);
    setError(null);
    try {
      const result = await api.pqSend(review.from.id, review.to, review.valueWei);
      onDone({ to: review.to, valueWei: review.valueWei, result });
    } catch (e) {
      setError(walletError(e, t));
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
          {quote.blocked && <CardRow tone="info" icon={Clock} desc={t("pq.send.blocked", { time })} />}
          {quote.queued && !quote.blocked && <CardRow tone="info" icon={ListPlus} desc={t("pq.send.willQueue")} />}
          <CardRow tone="info" icon={Clock} desc={t("pq.send.timing", { time })} />
          {error && <CardRow tone="critical" icon={OctagonAlert} title={t("wallet.review.sendFailed")} desc={error} />}
        </CardRows>
      </GlowCard>

      <Rows as="dl">
        <Property label={t("wallet.send.from")}>
          <AddressAvatar address={review.from.address} size={20} />
          <span className="truncate">{label}</span>
        </Property>
        <Property label={t("wallet.review.fee")}>
          {t("pq.review.fee", { max: lax(quote.maxFeeWei), typical: lax(quote.typicalFeeWei) })}
        </Property>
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
        <button
          type="submit"
          className="btn btn-primary btn-lg min-w-56"
          disabled={busy || !quote.sufficient}
          autoFocus
        >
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
 * PQSentStep confirms a payment from a quantum-safe account, as the
 * standard Sent step does: on its way, and when it's final; or queued
 * behind the payment waiting.
 */
export function PQSentStep({ done }: { done: PQDone }) {
  const t = useT();
  const { time } = useFinality();
  const queued = done.result.queued;
  return (
    <SentLayout
      title={queued ? t("pq.sent.queuedTitle") : t("wallet.sent.title")}
      desc={queued ? t("pq.send.queuedDone") : t("wallet.sent.desc", { amount: lax(done.valueWei) })}
      wait={queued ? t("pq.send.timing", { time }) : t("pq.sent.wait", { time })}
    >
      <Rows as="dl" className="w-full text-left">
        <SentTo address={done.to} />
        {done.result.hash && <SentHash hash={done.result.hash} />}
      </Rows>
    </SentLayout>
  );
}
