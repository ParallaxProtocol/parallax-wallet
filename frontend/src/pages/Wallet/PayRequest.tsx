import { useEffect, useId, useState, type ReactNode } from "react";
import { useNavigate } from "react-router-dom";
import { motion } from "motion/react";
import {
  ArrowRight,
  Ban,
  CircleCheck,
  History,
  Hourglass,
  Link2,
  Loader2,
  OctagonAlert,
  ShieldAlert,
  ShieldCheck,
  Timer,
  TimerOff,
} from "lucide-react";
import {
  api,
  onEvent,
  walletError,
  type PayMatch,
  type PayRequest,
  type PayURI,
  type WalletAccount,
} from "../../lib/api";
import { formatLax, formatUnits, isAddress, parseUnits, sameAddress } from "../../lib/format";
import { accountLabel, canReceive, useWallet } from "../../lib/wallet";
import { useNode } from "../../lib/live";
import { useContacts } from "../../lib/contacts";
import { STAGGER, useStagger } from "../../lib/motion";
import { useNow } from "../../lib/useNow";
import { useAgo, useLang, useT } from "../../i18n";
import { CardRow } from "../../components/ui/CardRow";
import { StatusTile, timeLeft } from "../../components/ui/StatusTile";
import { Modal, ModalForm } from "../../components/ui/Modal";
import { Segmented } from "../../components/ui/Segmented";
import { QRCode } from "../../components/ui/QRCode";
import { CopyButton, Notice } from "../../components/ui/bits";
import { ScanCard } from "../../components/offline/QRScanner";
import { AccountSelect } from "./AccountSelect";
import { BigAmount, Field, useSummary } from "./common";
import { GroupedAddress } from "../../components/ui/AccountParts";
import { RecipientInput } from "./Send";

// Payment requests (docs/payment-requests-spec.md): the parallax: link that
// asks for an amount, made on Receive and paid on Send.

const LAX_DECIMALS = 18;

/** How long a request stays open: the choices Receive offers (§13.2), 24 hours first chosen. */
const EXPIRIES = [
  { value: "3600", key: "payreq.expiry.1h" },
  { value: "86400", key: "payreq.expiry.24h" },
  { value: "259200", key: "payreq.expiry.3d" },
  { value: "604800", key: "payreq.expiry.7d" },
] as const;
type Expiry = (typeof EXPIRIES)[number]["value"];

/** The longest memo, in characters (§4.2): the backend counts code points, the field UTF-16 units, the stricter. */
const MAX_MEMO = 280;

/** Where an account's history opens at one of its transactions, as History's own links do. */
export const historyAt = (account: string, tx: string) => `/history?${new URLSearchParams({ account, tx })}`;

/**
 * useExpiry says when a request expires, ticking as it nears: relative
 * ("in 23 hr"), absolute (the date and time), and whether it has passed.
 */
export function useExpiry(exp: number) {
  const ago = useAgo();
  const { lang } = useLang();
  const now = useNow(15_000);
  return {
    expired: exp > 0 && now / 1000 >= exp,
    relative: exp > 0 ? ago(exp, now) : "",
    at: exp > 0 ? new Date(exp * 1000).toLocaleString(lang, { dateStyle: "medium", timeStyle: "short" }) : "",
  };
}

/**
 * RequestForm is the New request sheet's form: the amount large, as Send's,
 * as its subject; then which account is paid, for how long the request
 * stays open, who's asked (if anyone: the request then goes to their
 * payment inbox as well as being a link) and a memo for the payer. Its
 * actions are the sheet's footer.
 */
export function RequestForm({
  account,
  onMade,
  onCancel,
  payer: askOf = "",
}: {
  account: WalletAccount;
  onMade: (r: PayRequest) => void;
  onCancel: () => void;
  /** Who it's asked of, filled in: a contact's Request. */
  payer?: string;
}) {
  const t = useT();
  const amountId = useId();
  const [amount, setAmount] = useState("");
  const [expiry, setExpiry] = useState<Expiry>("86400");
  const [memo, setMemo] = useState("");
  const [payer, setPayer] = useState(askOf);
  const { view } = useSummary(account.address);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const wei = parseUnits(amount, LAX_DECIMALS);
  const payerTrim = payer.trim();
  const payerOk = payerTrim === "" || (isAddress(payerTrim) && payerTrim.startsWith("0x"));
  const ready = wei !== null && wei > 0n && payerOk && !busy;

  const make = async () => {
    if (!ready) return;
    setBusy(true);
    setError(null);
    try {
      onMade(
        await api.payRequestCreate({
          account: account.address,
          amountWei: wei!.toString(),
          expiresIn: Number(expiry),
          memo,
          payer: payerTrim || undefined,
        }),
      );
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <ModalForm
      busy={busy}
      onSubmit={make}
      footer={
        <>
          <button type="button" className="btn btn-secondary" onClick={onCancel}>
            {t("common.cancel")}
          </button>
          <button type="submit" className="btn btn-primary" disabled={!ready}>
            {payerTrim ? t("payreq.create.send") : t("payreq.create.cta")}
            <ArrowRight className="size-3.5" />
          </button>
        </>
      }
    >
      <div className="flex flex-col items-center gap-2 pb-1">
        <label htmlFor={amountId} className="text-sm font-medium text-muted-foreground">
          {t("payreq.create.amount")}
        </label>
        <BigAmount id={amountId} value={amount} onChange={setAmount} autoFocus />
        {amount && wei === null && (
          <span className="text-sm text-critical-ink" role="alert">
            {t("wallet.err.badAmount")}
          </span>
        )}
      </div>
      <Field label={t("payreq.create.account")}>
        {/* Those that can receive: a quantum-safe account once it's activated */}
        {(id) => <AccountSelect id={id} only={canReceive} />}
      </Field>
      <Field label={t("payreq.create.expiry")} hint={t("payreq.create.expiryHint")}>
        {() => (
          <Segmented<Expiry>
            className="self-start"
            value={expiry}
            onChange={setExpiry}
            options={EXPIRIES.map((e) => ({ value: e.value, label: t(e.key) }))}
          />
        )}
      </Field>
      <Field
        label={t("payreq.create.payer")}
        hint={t("payreq.create.payerHint")}
        error={payerTrim && !payerOk && /^0x[0-9a-f]*$/i.test(payerTrim) ? t("wallet.err.badRecipient") : null}
      >
        {(id) => (
          <RecipientInput
            id={id}
            value={payer}
            onChange={setPayer}
            from={account.address}
            view={view}
            autoFocus={false}
            placeholder={t("payreq.create.payerPlaceholder")}
          />
        )}
      </Field>
      <Field label={t("payreq.create.memo")} hint={t("payreq.create.memoHint")}>
        {(id) => (
          <input
            id={id}
            className="input"
            value={memo}
            maxLength={MAX_MEMO}
            placeholder={t("payreq.create.memoPlaceholder")}
            onChange={(e) => setMemo(e.target.value)}
            autoComplete="off"
          />
        )}
      </Field>
      {error && <Notice tone="critical">{error}</Notice>}
    </ModalForm>
  );
}

/**
 * RequestShare is a request made, to share: what it asks, large, under
 * what became of it, and its link as a QR code for the payer's wallet to
 * scan and to copy, faded once it's of no more use. It heads the sheet
 * once the request is made and the inspector's view of one.
 */
export function RequestShare({ request }: { request: PayRequest }) {
  const t = useT();
  const stagger = useStagger();
  const now = useNow(15_000);
  // Past use: paid, no longer followed, or expired with nothing on its way
  const done =
    request.state === "paid" ||
    request.state === "settled" ||
    request.state === "cancelled" ||
    request.state === "expired" ||
    request.state === "declined";
  return (
    <motion.div {...stagger} className="flex flex-col items-center gap-5 text-center">
      <motion.div variants={STAGGER.item} className="flex flex-col items-center gap-2.5">
        <StatusTile
          status={request.state}
          ring={request.state === "open" ? timeLeft(request.created, request.exp, now) : undefined}
        />
        <span className="flex items-baseline gap-2">
          <span className="text-4xl font-semibold tracking-tight tabular-nums">
            {formatUnits(request.amountWei, LAX_DECIMALS)}
          </span>
          <span className="text-xl font-medium text-muted-foreground">LAX</span>
        </span>
        {/* As typed, made safe by the backend: plain text, never a link */}
        {request.memo && <span className="selectable max-w-sm break-words text-muted-foreground">{request.memo}</span>}
      </motion.div>
      <motion.div
        variants={STAGGER.item}
        className={`rounded-3xl bg-white p-3 shadow-[0_12px_40px_-12px_rgb(0_0_0/45%)] ring-1 ring-black/5 transition-opacity ${
          done ? "opacity-40" : ""
        }`}
      >
        <QRCode value={request.uri} label={t("payreq.made.qr")} className="size-52" />
      </motion.div>
      <motion.div variants={STAGGER.item} className="flex flex-col items-center gap-2">
        <CopyButton value={request.uri} label flat className="min-w-40" />
        <p className="max-w-sm text-sm text-muted-foreground">{t("payreq.made.desc")}</p>
      </motion.div>
    </motion.div>
  );
}

/**
 * RequestStatus is what became of a request made, as rows: paid, and by
 * whom, with its payment; stopped; declined; on its way; or when it
 * expires, and, sent to no one, that the payer can't tell where it came
 * from (the link names no inbox for their wallet to check it by, §4.5).
 * Then whatever needs the user: a payment its payer said they made that
 * the chain doesn't show, transfers that may be its payment to confirm or
 * set aside (a link names no payer, so none counts unasked, §9.2), and any
 * second payment of it.
 */
export function RequestStatus({ request, refresh }: { request: PayRequest; refresh: () => void }) {
  const t = useT();
  const ago = useAgo();
  const now = useNow(15_000);
  const name = useCounterpartyName();
  const navigate = useNavigate();
  const { expired, relative, at } = useExpiry(request.exp);
  const [error, setError] = useState<string | null>(null);
  const paid = request.paid && (request.state === "paid" || request.state === "settled") ? request.paid : null;
  const act = async (f: () => Promise<void>) => {
    setError(null);
    try {
      await f();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      refresh();
    }
  };
  return (
    <div className="flex flex-col divide-y divide-border overflow-hidden rounded-xl border border-panel-edge bg-surface/60">
      {paid ? (
        <CardRow
          inPanel
          tone="good"
          icon={CircleCheck}
          title={request.state === "settled" ? t("payreq.made.settledTitle") : t("payreq.made.paidTitle")}
          desc={withNode(t("payreq.made.paid", { from: SLOT, when: ago(paid.timestamp) }), name(paid.from))}
          action={
            <button
              type="button"
              className="btn btn-tinted shrink-0"
              onClick={() => navigate(historyAt(request.to, paid.tx))}
            >
              <History className="size-3.5" />
              {t("payreq.viewPayment")}
            </button>
          }
        />
      ) : request.state === "cancelled" ? (
        <CardRow
          inPanel
          tone="info"
          icon={Ban}
          title={t("payreq.made.cancelledTitle")}
          desc={t("payreq.made.cancelled")}
        />
      ) : request.state === "declined" ? (
        <CardRow
          inPanel
          tone="warn"
          icon={Ban}
          title={t("payreq.made.declinedTitle")}
          desc={t("payreq.made.declined")}
        />
      ) : request.state === "paying" ? (
        <CardRow
          inPanel
          tone="info"
          icon={Hourglass}
          title={t("payreq.made.payingTitle")}
          desc={t("payreq.made.paying")}
        />
      ) : (
        <>
          <CardRow
            inPanel
            tone={expired ? "warn" : "info"}
            icon={expired ? TimerOff : Timer}
            title={expired ? t("payreq.made.expiredTitle") : t("payreq.expires", { when: relative })}
            desc={expired ? t("payreq.made.expired") : t("payreq.expiresAt", { at })}
          />
          {!request.payerInbox && (
            <CardRow
              inPanel
              tone="info"
              icon={Link2}
              title={t("payreq.made.linkOnlyTitle")}
              desc={t("payreq.made.linkOnly")}
            />
          )}
        </>
      )}
      <RequestChecks request={request} act={act} now={now} withDuplicates />
      {error && <CardRow inPanel tone="critical" icon={OctagonAlert} desc={error} />}
    </div>
  );
}

/**
 * RequestChecks are the rows under a request that need the user: a
 * payment its payer said they made by a transaction the chain doesn't show
 * paying it (§9.2), transfers that may be its payment, to confirm or set
 * aside, and, in the inspector, what paid it again, to know of (§9.4).
 */
export function RequestChecks({
  request: r,
  act,
  now,
  withDuplicates,
}: {
  request: PayRequest;
  act: (f: () => Promise<void>) => void;
  now: number;
  withDuplicates?: boolean;
}) {
  const t = useT();
  const ago = useAgo();
  const name = useCounterpartyName();
  const matches = [
    ...r.candidates.map((m) => ({ m, dup: false })),
    ...(withDuplicates ? r.duplicates.map((m) => ({ m, dup: true })) : []),
  ];
  return (
    <>
      {r.claimNotFound && r.claimed && (
        <CardRow
          inPanel
          tone="warn"
          icon={ShieldAlert}
          title={withNode(t("payreq.match.claimed", { from: SLOT }), name(r.claimed.from))}
          desc={t("payreq.match.claimedDesc")}
        />
      )}
      {matches.map(({ m, dup }) => (
        <MatchRow
          key={m.tx}
          match={m}
          duplicate={dup}
          from={name(m.from)}
          when={m.timestamp ? ago(m.timestamp, now) : ""}
          onConfirm={() => act(() => api.payRequestConfirm(r.id, m.tx))}
          onReject={() => act(() => api.payRequestReject(r.id, m.tx))}
        />
      ))}
    </>
  );
}

/**
 * usePayRequests reads the requests the wallet made to an account ("" for
 * every account; null not at all), again as the head moves (each is
 * checked against the chain as it's read) and every few seconds for the
 * pool; refresh reads them now, after a change.
 */
export function usePayRequests(address: string | null) {
  const node = useNode();
  const head = node?.currentBlock ?? 0;
  const [list, setList] = useState<PayRequest[] | null>(null);
  const [tick, setTick] = useState(0);
  useEffect(() => setList(null), [address]);
  useEffect(() => {
    if (address === null) return;
    const id = setInterval(() => setTick((n) => n + 1), 10_000);
    // An answer to one came in: read again now
    const off = onEvent("payrequests", () => setTick((n) => n + 1));
    return () => {
      clearInterval(id);
      off();
    };
  }, [address]);
  useEffect(() => {
    if (address === null) return;
    let alive = true;
    api.payRequests(address).then(
      (l) => alive && setList(l ?? []),
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [address, head, tick]);
  return { list, refresh: () => setTick((n) => n + 1) };
}

/**
 * useCounterpartyName names who a payment came from as the wallet knows
 * them: one of its accounts, a contact (never a name a memo gives, §7.4),
 * else the whole address, grouped as a card number is to check.
 */
export function useCounterpartyName() {
  const t = useT();
  const { info } = useWallet();
  const { byAddress } = useContacts();
  return (a: string): ReactNode => {
    const accounts = info?.accounts ?? [];
    const own = accounts.find((x) => sameAddress(x.address, a));
    return own ? accountLabel(own, accounts, t) : (byAddress(a)?.name ?? <GroupedAddress address={a} />);
  };
}

/** The placeholder a node takes in a translation (withNode): a character no string holds. */
export const SLOT = "\u0000";

/** withNode is a translated sentence, made with SLOT for one of its placeholders, with node in its place: a grouped address within words. */
export function withNode(text: string, node: ReactNode): ReactNode {
  const [before, after = ""] = text.split(SLOT);
  return (
    <>
      {before}
      {node}
      {after}
    </>
  );
}

/**
 * MatchRow is a transfer found for a request, under its row: on its way
 * (in the pool), one that may be its payment, with "It's this" and "Not
 * this", or, once it's paid, a second payment of it (§9.4).
 */
function MatchRow({
  match,
  duplicate,
  from,
  when,
  onConfirm,
  onReject,
}: {
  match: PayMatch;
  duplicate: boolean;
  from: ReactNode;
  when: string;
  onConfirm: () => void;
  onReject: () => void;
}) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const pending = match.kind === "pending";
  const sentence = t(
    duplicate
      ? "payreq.match.duplicate"
      : pending
        ? "payreq.match.pending"
        : match.kind === "late"
          ? "payreq.match.late"
          : "payreq.match.possible",
    { from: when ? `${SLOT} · ${when}` : SLOT },
  );
  const title = withNode(sentence, from);
  const desc = duplicate
    ? t("payreq.match.duplicateDesc")
    : pending
      ? t("payreq.match.pendingDesc")
      : t("payreq.match.possibleDesc");
  const run = (f: () => void) => {
    setBusy(true);
    f();
  };
  return (
    <CardRow
      inPanel
      tone={duplicate || match.kind === "late" ? "warn" : pending ? "info" : "good"}
      icon={pending ? Hourglass : CircleCheck}
      title={title}
      desc={desc}
      action={
        !duplicate &&
        !pending && (
          <div className="flex shrink-0 items-center gap-1.5">
            <button type="button" className="btn btn-ghost btn-sm" disabled={busy} onClick={() => run(onReject)}>
              {t("payreq.match.reject")}
            </button>
            <button type="button" className="btn btn-tinted btn-sm" disabled={busy} onClick={() => run(onConfirm)}>
              {t("payreq.match.confirm")}
            </button>
          </div>
        )
      }
    />
  );
}

/** CancelRequestModal asks before the wallet stops following a request: what that does, and doesn't. */
export function CancelRequestModal({
  request,
  onClose,
  onDone,
}: {
  request: PayRequest | null;
  onClose: () => void;
  onDone: () => void;
}) {
  const t = useT();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => setError(null), [request]);
  const go = async () => {
    if (!request || busy) return;
    setBusy(true);
    setError(null);
    try {
      await api.payRequestCancel(request.id);
      onDone();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };
  return (
    <Modal
      open={!!request}
      onClose={onClose}
      title={t("payreq.cancel.title")}
      subtitle={
        request ? `${formatLax(request.amountWei, 6)} LAX${request.memo ? ` · ${request.memo}` : ""}` : undefined
      }
      icon={<Ban className="size-4" />}
    >
      {request && (
        <ModalForm
          busy={busy}
          onSubmit={go}
          footer={
            <>
              <button type="button" className="btn btn-secondary" onClick={onClose}>
                {t("common.cancel")}
              </button>
              <button type="submit" className="btn btn-primary" disabled={busy} autoFocus>
                {busy && <Loader2 className="size-3.5 animate-spin" />}
                {t("payreq.cancel.cta")}
              </button>
            </>
          }
        >
          <p className="text-muted-foreground">{t("payreq.cancel.desc")}</p>
          {error && <Notice tone="critical">{error}</Notice>}
        </ModalForm>
      )}
    </Modal>
  );
}

/**
 * PayRequestRows are the rows a request being paid puts at the foot of
 * Send's amount card: who asked, as far as the wallet can tell (§4.5,
 * which the UI must show), the memo, and when it expires, or that it has
 * and can't be paid (§9.3). `onClear` lets go of it, and of what it set.
 */
export function PayRequestRows({ request, onClear }: { request: PayURI; onClear?: () => void }) {
  const t = useT();
  const { expired, relative, at } = useExpiry(request.exp);
  const clear = onClear && (
    <button type="button" className="btn btn-tinted shrink-0" onClick={onClear}>
      {t("payreq.pay.clear")}
    </button>
  );
  if (expired) {
    return (
      <CardRow
        tone="critical"
        icon={TimerOff}
        title={t("payreq.pay.expiredTitle")}
        desc={t("payreq.pay.expired", { at })}
        action={clear}
      />
    );
  }
  const verified = request.verification === "verified";
  return (
    <CardRow
      tone={verified ? "good" : request.verification === "unverified" ? "warn" : "info"}
      icon={verified ? ShieldCheck : request.verification === "unverified" ? ShieldAlert : Link2}
      title={request.memo ? t("payreq.pay.titleMemo", { memo: request.memo }) : t("payreq.pay.title")}
      desc={
        <>
          {t(`payreq.pay.${request.verification}`)}
          {request.exp > 0 && <> {t("payreq.pay.expires", { when: relative })}</>}
        </>
      }
      action={clear}
    />
  );
}

/** Whether a request's expiry has passed now: checked again as it's paid, however long the review stayed open. */
export const requestExpired = (r: PayURI) => r.exp > 0 && Date.now() / 1000 >= r.exp;

/** Whether text could be a payment link, to scan on rather than refuse: the scheme, in any case. */
export const looksLikePayURI = (text: string) => /^\s*parallax:/i.test(text);

/**
 * RequestScan reads a request to pay from the camera, a file or the
 * clipboard, as the offline signer's documents are read: the camera as the
 * step's subject, what was wrong with the last code at its foot.
 */
export function RequestScan({ onRequest, onBack }: { onRequest: (r: PayURI) => void; onBack: () => void }) {
  const t = useT();
  const [error, setError] = useState<string | null>(null);
  return (
    <div className="flex flex-col gap-5">
      <ScanCard
        title={t("payreq.scan.title")}
        desc={t("payreq.scan.desc")}
        hint={t("payreq.scan.hint")}
        error={error}
        accept={(text) => (looksLikePayURI(text) ? null : t("payreq.err.notURI"))}
        onScan={async (text) => {
          setError(null);
          try {
            onRequest(await api.payURIParse(text));
          } catch (e) {
            setError(walletError(e, t));
          }
        }}
        onBack={onBack}
      />
    </div>
  );
}
