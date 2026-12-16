import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { Link, useNavigate, useSearchParams } from "react-router-dom";
import { AnimatePresence, motion } from "motion/react";
import {
  ArrowDown,
  ArrowLeft,
  ArrowRight,
  BookUser,
  Plus,
  Check,
  Info,
  Loader2,
  Lock,
  OctagonAlert,
  QrCode,
  Radar,
  RefreshCw,
  ScanLine,
  Send as SendIcon,
  TriangleAlert,
  Usb,
  X,
} from "lucide-react";
import {
  api,
  SendQuote,
  SentTx,
  SigningRequest,
  walletError,
  type PayURI,
  type AddressView,
  type HardwareKind,
  type WalletAccount,
} from "../../lib/api";
import { DEVICE_NAME, HardwareReady } from "../../components/hardware/Device";
import {
  formatGwei,
  formatInt,
  formatLax,
  formatPercent,
  formatUnits,
  grouped,
  isAddress,
  parseUnits,
  sameAddress,
  shortHex,
} from "../../lib/format";
import { useContacts } from "../../lib/contacts";
import {
  FADE_IN,
  FADE_OUT,
  POPUP,
  POPUP_ROW,
  POPUP_ROWS,
  SPRING,
  STAGGER,
  useStagger,
  useStepSwap,
} from "../../lib/motion";
import { DocCard } from "../../components/offline/parts";
import { docFileName } from "../../lib/offline";
import { BroadcastFlow } from "../Offline/Broadcast";
import { syncProgress, useNode } from "../../lib/live";
import { accountLabel, canReceive, canSend, useWallet } from "../../lib/wallet";
import { ToolbarAccessory } from "../../lib/toolbar";
import { useAgo, useT } from "../../i18n";
import { Panel, Property, Rows } from "../../components/ui/Panel";
import { TechnicalDetails } from "../../components/ui/TechnicalDetails";
import { CopyButton, Notice } from "../../components/ui/bits";
import { Segmented } from "../../components/ui/Segmented";
import { Pill } from "../../components/ui/Pill";
import { Banners, CardRow } from "../../components/ui/CardRow";
import { StatusTile } from "../../components/ui/StatusTile";
import { Address, BigAmount, DrawnCheck, Field, NodeOffRow, useSummary } from "./common";
import { GlowCard } from "../../components/ui/GlowCard";
import { Steps } from "./flow";
import { AccountSelect } from "./AccountSelect";
import { PAGE_WIDE } from "../../lib/layout";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { GroupedAddress, QuantumSafeBadge, ShortAddress } from "../../components/ui/AccountParts";
import { usePopup } from "../../components/ui/popup";
import { PQReviewStep, PQSentStep, type PQDone, type PQReview } from "./SendQuantumSafe";
import { notMadeAccount, putAwayNotMade, useQuantumSafe } from "../../lib/pqAccount";
import { toActivity } from "./Activity";
import { Tooltip } from "../../components/ui/Tooltip";
import { looksLikePayURI, PayRequestRows, RequestScan, requestExpired } from "./PayRequest";
import { useNow } from "../../lib/useNow";

const LAX_DECIMALS = 18;
const GWEI_DECIMALS = 9;

type FeeMode = "suggested" | "custom";

/**
 * SendPage moves LAX out of the selected account in three steps: what to
 * send and where, a review of exactly what will be signed (the full
 * recipient, the amount, the fee the node worked out), and the account's
 * password to sign it with. The backend checks every field again before
 * it signs: this page only asks.
 */
export default function SendPage() {
  const t = useT();
  const { info, account } = useWallet();
  const [quote, setQuote] = useState<SendQuote | null>(null);
  const [sent, setSent] = useState<SentTx | null>(null);
  // A payment from a quantum-safe account, made in its own way (docs/virtual-sphincsplus-spec.md §10)
  const [pqReview, setPQReview] = useState<PQReview | null>(null);
  const [pqDone, setPQDone] = useState<PQDone | null>(null);
  // A watch-only account's send: its signing request, then scanning back
  // the transaction the offline signer made of it
  const [request, setRequest] = useState<SigningRequest | null>(null);
  const [scanning, setScanning] = useState(false);
  // The form keeps what was typed while the review shows. The contacts page
  // opens it with a contact's address (/send?to=0x…), a payment to send
  // again with its amount too (&amount=, in LAX), and one a quantum-safe
  // account didn't make with what puts its row away once it's sent again:
  // the same amount to the same address, from that account (&notMade=,
  // notMadeKey)
  const [params, setParams] = useSearchParams();
  const [to, setTo] = useState(params.get("to") ?? "");
  const [amount, setAmount] = useState(params.get("amount") ?? "");
  const [again, setAgain] = useState<{ key: string; to: string; valueWei: string; from: string } | null>(null);
  const [feeMode, setFeeMode] = useState<FeeMode>("suggested");
  const [gwei, setGwei] = useState("");
  // A payment request being paid (docs/payment-requests-spec.md §13.2):
  // scanned, pasted, or opened as /send?pay=<parallax: link>. One that
  // asks for a payment it can match locks the recipient and the amount
  const [payReq, setPayReq] = useState<PayURI | null>(null);
  const [scanningReq, setScanningReq] = useState(false);
  const [reqError, setReqError] = useState<string | null>(null);
  const takeRequest = (r: PayURI) => {
    setTo(r.address);
    if (r.amountWei) setAmount(formatUnits(r.amountWei, 18));
    // A plain address fills the recipient, and is nothing more to show
    setPayReq(r.request || r.amountWei || r.memo ? r : null);
    setAgain(null);
    setReqError(null);
    setScanningReq(false);
  };
  const readRequest = async (text: string) => {
    try {
      takeRequest(await api.payURIParse(text));
    } catch (e) {
      setReqError(walletError(e, t));
    }
  };
  const clearRequest = () => {
    setPayReq(null);
    setTo("");
    setAmount("");
  };

  // Another account selected: start over, nothing carried across
  useEffect(() => {
    setQuote(null);
    setSent(null);
    setPQReview(null);
    setPQDone(null);
    setRequest(null);
    setScanning(false);
  }, [account?.id]);

  // Opened with a payment link
  const payParam = params.get("pay");
  useEffect(() => {
    if (!payParam) return;
    setQuote(null);
    setSent(null);
    setPQReview(null);
    setPQDone(null);
    setParams({}, { replace: true });
    readRequest(payParam);
    // readRequest is this render's: only a new link reads again
  }, [payParam, setParams]);

  // Sent here again from a contact, while already on this page
  const toParam = params.get("to");
  const amountParam = params.get("amount");
  const notMadeParam = params.get("notMade");
  useEffect(() => {
    if (!toParam) return;
    setPayReq(null);
    setTo(toParam);
    if (amountParam) setAmount(amountParam);
    const againWei = amountParam ? parseUnits(amountParam, 18) : null;
    const againFrom = notMadeParam ? notMadeAccount(notMadeParam) : null;
    setAgain(
      notMadeParam && againWei !== null && againFrom
        ? { key: notMadeParam, to: toParam, valueWei: againWei.toString(), from: againFrom }
        : null,
    );
    setQuote(null);
    setSent(null);
    setPQReview(null);
    setPQDone(null);
    setParams({}, { replace: true });
  }, [toParam, amountParam, notMadeParam, setParams]);

  const done = sent || pqDone;
  const reviewing = quote || pqReview;
  const step = done
    ? "sent"
    : scanning
      ? "scan"
      : request
        ? "request"
        : reviewing
          ? "review"
          : scanningReq
            ? "scanRequest"
            : "form";
  const swap = useStepSwap(step);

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
  const watch = account.watchOnly;
  const steps = watch
    ? [
        t("wallet.send.step.details"),
        t("wallet.send.review"),
        t("offline.send.step.sign"),
        t("offline.send.step.broadcast"),
      ]
    : [t("wallet.send.step.details"), t("wallet.send.review"), t("wallet.sent.title")];
  const current = watch ? (scanning ? 3 : request ? 2 : quote ? 1 : 0) : done ? 3 : reviewing ? 1 : 0;

  return (
    <div className={`flex flex-col gap-6 p-5 ${PAGE_WIDE}`}>
      <ToolbarAccessory>
        {/* On the form, the way to pay a request by its code; past it, where the send is */}
        {step === "form" ? (
          <motion.button
            type="button"
            onClick={() => setScanningReq(true)}
            whileTap={{ scale: 0.96 }}
            className="no-drag glass flex h-9 items-center gap-1.5 rounded-full px-3.5 font-medium text-foreground/80 transition-colors hover:text-foreground"
          >
            <ScanLine className="size-4" />
            {t("payreq.scan.cta")}
          </motion.button>
        ) : (
          <Steps steps={steps} current={current} />
        )}
      </ToolbarAccessory>
      <AnimatePresence mode="wait">
        <motion.div key={step} {...swap}>
          {pqDone ? (
            <PQSentStep done={pqDone} />
          ) : sent && quote ? (
            <Sent tx={sent} quote={quote} />
          ) : pqReview ? (
            <PQReviewStep
              review={pqReview}
              label={accountLabel(pqReview.from, info.accounts, t)}
              onBack={() => setPQReview(null)}
              onDone={(d) => {
                // Sent again: the payment not made is put away, its row with it; not
                // for another amount, recipient or account, which is another payment
                if (
                  again &&
                  sameAddress(d.to, again.to) &&
                  BigInt(d.valueWei) === BigInt(again.valueWei) &&
                  pqReview.from.id === again.from
                ) {
                  putAwayNotMade(again.key);
                  setAgain(null);
                }
                setPQDone(d);
              }}
            />
          ) : scanning && request ? (
            <BroadcastFlow expect={request.tx.id} onBack={() => setScanning(false)} />
          ) : request ? (
            <div className="flex flex-col gap-5">
              <DocCard
                doc={request.doc}
                fingerprint={request.tx.fingerprint}
                fileName={docFileName("request", request.tx.nonce, request.tx.fingerprint)}
                title={t("offline.send.requestTitle")}
                desc={t("offline.send.requestDesc")}
              />
              <div className="flex justify-center">
                <button
                  type="button"
                  className="btn btn-primary btn-lg min-w-64 rounded-full"
                  onClick={() => setScanning(true)}
                >
                  <ScanLine className="size-4" />
                  {t("offline.send.scanSigned")}
                </button>
              </div>
              <p className="text-center text-sm text-muted-foreground">{t("offline.send.later")}</p>
            </div>
          ) : quote ? (
            <Review
              payRequest={payReq?.request ? payReq : undefined}
              quote={quote}
              label={label}
              watchOnly={watch}
              hardware={account.hardware || undefined}
              onBack={() => setQuote(null)}
              onSent={setSent}
              onRequest={setRequest}
            />
          ) : scanningReq ? (
            <RequestScan onRequest={takeRequest} onBack={() => setScanningReq(false)} />
          ) : (
            <SendForm
              account={account}
              state={{ to, amount, feeMode, gwei }}
              set={{ setTo, setAmount, setFeeMode, setGwei }}
              payRequest={{
                request: payReq,
                error: reqError,
                onScan: () => setScanningReq(true),
                onPaste: readRequest,
                onClear: clearRequest,
              }}
              onQuote={setQuote}
              onPQReview={setPQReview}
            />
          )}
        </motion.div>
      </AnimatePresence>
    </div>
  );
}

/** The custom price's field, at its width in the fee switch; Custom's own width is its label's. */
const FEE_FIELD_WIDTH = 152;
/** The fee switch's well, round its segments (p-[3px]). */
const FEE_INSET = 3;

/**
 * FeeSwitch picks the network fee, as a segmented control does, Auto or
 * Custom: chosen, Custom opens out into the price's own field. One lit
 * thumb glides from Auto onto Custom and widens with it into the field's
 * well, on the same spring as the segment, Custom's name giving way to the
 * field as it goes; Auto draws it all back. Both stay laid out throughout,
 * so nothing jumps as one replaces the other.
 */
function FeeSwitch({
  id,
  mode,
  onMode,
  gwei,
  onGwei,
}: {
  id: string;
  mode: FeeMode;
  onMode: (m: FeeMode) => void;
  gwei: string;
  onGwei: (v: string) => void;
}) {
  const t = useT();
  const custom = mode === "custom";
  const auto = useRef<HTMLButtonElement>(null);
  const field = useRef<HTMLInputElement>(null);
  // Auto's width, as its label sets it in the interface's language: where the thumb starts, and where Custom does
  const [autoWidth, setAutoWidth] = useState<number | null>(null);
  const autoLabel = t("wallet.send.feeAuto");
  useLayoutEffect(() => {
    if (auto.current) setAutoWidth(auto.current.offsetWidth);
  }, [autoLabel]);

  // The field takes the focus as it opens on a click, not as the form returns from its review already custom
  const opened = useRef(false);
  useEffect(() => {
    if (custom && opened.current) field.current?.focus();
    opened.current = true;
  }, [custom]);

  return (
    <div
      role="radiogroup"
      aria-label={t("wallet.send.fee")}
      className="relative inline-flex w-fit rounded-[10px] bg-segment-well p-[3px]"
    >
      {/* The one thumb, under whichever segment is chosen */}
      {autoWidth !== null && (
        <motion.span
          aria-hidden
          className="absolute top-[3px] bottom-[3px] left-0 rounded-[7px] bg-segment-thumb shadow-[var(--shadow-segment)]"
          initial={false}
          animate={{
            x: custom ? FEE_INSET + autoWidth : FEE_INSET,
            width: custom ? FEE_FIELD_WIDTH : autoWidth,
          }}
          transition={SPRING}
        />
      )}
      <button
        ref={auto}
        type="button"
        role="radio"
        aria-checked={!custom}
        onClick={() => onMode("suggested")}
        className={`relative h-7 min-w-20 rounded-[7px] px-4 font-medium whitespace-nowrap transition-colors duration-200 ${
          custom ? "text-muted-foreground hover:text-foreground" : "text-foreground"
        }`}
      >
        {autoLabel}
      </button>
      <motion.div
        className="relative h-7 overflow-hidden rounded-[7px]"
        // At rest as wide as Custom's name; open, the field's width
        initial={false}
        animate={{ width: custom ? FEE_FIELD_WIDTH : "auto" }}
        transition={SPRING}
      >
        {/* Custom's name: it sets the segment's width at rest, and fades as the field opens over it */}
        <motion.button
          type="button"
          role="radio"
          aria-checked={custom}
          tabIndex={custom ? -1 : 0}
          onClick={() => onMode("custom")}
          className={`relative h-full min-w-20 px-4 font-medium whitespace-nowrap text-muted-foreground transition-colors hover:text-foreground ${
            custom ? "pointer-events-none" : ""
          }`}
          initial={false}
          animate={{ opacity: custom ? 0 : 1, transition: custom ? FADE_OUT : FADE_IN }}
        >
          {t("wallet.send.feeManual")}
        </motion.button>
        {/* The price's field, laid out at its full width throughout, uncovered as the segment widens */}
        <motion.label
          className={`absolute inset-y-0 left-0 flex items-center ${custom ? "" : "pointer-events-none"}`}
          style={{ width: FEE_FIELD_WIDTH }}
          initial={false}
          animate={{
            opacity: custom ? 1 : 0,
            transition: custom ? { ...FADE_IN, delay: 0.06 } : FADE_OUT,
          }}
        >
          <input
            ref={field}
            id={id}
            className="h-full w-full min-w-0 bg-transparent pr-12 pl-3 font-medium tabular-nums outline-none placeholder:text-faint"
            inputMode="decimal"
            placeholder="1"
            value={gwei}
            onChange={(e) => onGwei(e.target.value.replace(",", "."))}
            aria-label={t("wallet.send.gasPrice")}
            autoComplete="off"
            disabled={!custom}
          />
          <span className="pointer-events-none absolute right-3 text-sm text-muted-foreground">gwei</span>
        </motion.label>
      </motion.div>
    </div>
  );
}

type NotReady = { kind: "stopped" | "noPeers" | "syncing" };

/** The node's readiness to send: why not, or null when it can. */
function useNotReady(): NotReady | null {
  const node = useNode();
  if (!node?.running) return { kind: "stopped" };
  // The development chain has no peers: it seals what it is sent itself
  if (node.peers === 0 && !node.devChain) return { kind: "noPeers" };
  if (node.syncing) return { kind: "syncing" };
  return null;
}

/**
 * SendButton is the form's one button: Review once the node can send.
 * Before, it says what the node is waiting on; the amount card says why,
 * and while the node is off holds the way to connect. What's typed stays
 * meanwhile.
 */
function SendButton({ notReady, ready, busy }: { notReady: NotReady | null; ready: boolean; busy: boolean }) {
  const t = useT();
  const node = useNode();
  const progress = syncProgress(node);

  if (notReady && notReady.kind !== "stopped") {
    return (
      <div className="flex justify-center">
        <button type="button" className="btn btn-primary btn-lg min-w-64 rounded-full" disabled>
          <Loader2 className="size-4 animate-spin" />
          {notReady.kind === "syncing" ? t("wallet.send.syncing") : t("wallet.send.findingPeers")}
          {notReady.kind === "syncing" && progress > 0 && (
            <span className="tabular-nums">{formatPercent(progress)}</span>
          )}
        </button>
      </div>
    );
  }
  return (
    <div className="flex justify-center">
      <button
        type="submit"
        className="btn btn-primary btn-lg min-w-64 rounded-full"
        disabled={!!notReady || !ready || busy}
      >
        {busy && <Loader2 className="size-4 animate-spin" />}
        {t("wallet.send.review")}
        {!busy && <ArrowRight className="size-4" />}
      </button>
    </div>
  );
}

function SendForm({
  account,
  state,
  set,
  payRequest,
  onQuote,
  onPQReview,
}: {
  /** The account it sends from. */
  account: WalletAccount;
  /** The payment request being paid, if any, and the ways to read one or let it go. */
  payRequest: {
    request: PayURI | null;
    error: string | null;
    onScan: () => void;
    onPaste: (text: string) => void;
    onClear: () => void;
  };
  state: { to: string; amount: string; feeMode: FeeMode; gwei: string };
  set: {
    setTo: (v: string) => void;
    setAmount: (v: string) => void;
    setFeeMode: (v: FeeMode) => void;
    setGwei: (v: string) => void;
  };
  onQuote: (q: SendQuote) => void;
  onPQReview: (r: PQReview) => void;
}) {
  const t = useT();
  const stagger = useStagger();
  const notReady = useNotReady();
  const { info } = useWallet();
  const from = account.address;
  // A quantum-safe account pays in its own way (an intent), at the fee chosen as any account's
  const pqFrom = account.kind === "pq";
  // Its recent counterparties, and its balance, a quantum-safe account's too
  const { view } = useSummary(from);
  // The balance Max shows: the last read while another account's is, so the capsule doesn't jump
  const lastBalance = useRef("");
  if (view?.balanceWei) lastBalance.current = view.balanceWei;
  const shownBalance = view?.balanceWei || lastBalance.current;
  const [busy, setBusy] = useState<"max" | "quote" | null>(null);
  // The account shown now: an answer for one no longer selected is dropped,
  // so a review is never of another account than the one it says
  const current = useRef(account.id);
  current.current = account.id;
  // The price Suggested sends at, shown beside the switch: asked again each block
  const node = useNode();
  const head = node?.currentBlock ?? 0;
  const notReadyKind = notReady?.kind;
  const [suggestedWei, setSuggestedWei] = useState<string | null>(null);
  useEffect(() => {
    if (notReadyKind) {
      setSuggestedWei(null);
      return;
    }
    let live = true;
    api.walletSuggestedPrice(pqFrom).then(
      (p) => live && setSuggestedWei(p),
      () => live && setSuggestedWei(null),
    );
    return () => {
      live = false;
    };
  }, [pqFrom, head, notReadyKind]);
  const [error, setError] = useState<string | null>(null);
  // A quantum-safe account's Max leaves out what its payments waiting or
  // queued may still take: how much, said under it, for the amount set by Max
  const [held, setHeld] = useState<{ amount: string; committedWei: string } | null>(null);
  const { to, amount, feeMode, gwei } = state;
  const amountId = useId();
  const toId = useId();
  const feeId = useId();

  const payReq = payRequest.request;
  // A request to match is paid exactly: its recipient and amount are its own
  const locked = !!payReq?.request;
  // Re-read as time passes, so an expiry reached on the form shuts Review
  const now = useNow(15_000);
  const reqExpired = !!payReq && payReq.exp > 0 && now / 1000 >= payReq.exp;
  const toTrim = to.trim();
  const toOk = isAddress(toTrim) && toTrim.startsWith("0x");
  const valueWei = parseUnits(amount, LAX_DECIMALS);
  const priceWei = feeMode === "custom" ? parseUnits(gwei, GWEI_DECIMALS) : null;
  const feeOk = feeMode === "suggested" || (priceWei !== null && priceWei > 0n);
  const ready = !notReady && toOk && valueWei !== null && valueWei > 0n && feeOk && !reqExpired;

  const price = () => (feeMode === "custom" && priceWei !== null ? priceWei.toString() : "");

  // What it comes to, priced again as it's typed (a moment after the last key): the fee, the
  // total, and what the account holds after; a quantum-safe account's fee at its most
  const [live, setLive] = useState<{ fee: string; total: string; left: string | null; upTo: boolean } | null>(null);
  const priceKey = feeMode === "custom" && priceWei !== null ? priceWei.toString() : "";
  // Repricing, the last figures stay, dimmed, rather than dropping to dashes and back
  const [pricing, setPricing] = useState(false);
  useEffect(() => {
    if (!toOk || valueWei === null || valueWei <= 0n || !feeOk || notReadyKind) {
      setLive(null);
      setPricing(false);
      return;
    }
    setPricing(true);
    let alive = true;
    const value = valueWei;
    const id = window.setTimeout(async () => {
      try {
        if (pqFrom) {
          const q = await api.pqQuote(account.id, toTrim, value.toString(), priceKey);
          const total = value + BigInt(q.feeWei) + BigInt(q.topUpWei || "0");
          if (alive)
            setLive({
              fee: q.feeWei,
              total: total.toString(),
              left: q.sufficient ? (BigInt(q.balanceWei) - total).toString() : null,
              upTo: true,
            });
        } else {
          const q = await api.walletQuote(from, toTrim, value.toString(), priceKey);
          if (alive)
            setLive({
              fee: q.feeWei,
              total: q.totalWei,
              left: q.sufficient ? (BigInt(q.balanceWei) - BigInt(q.totalWei)).toString() : null,
              upTo: false,
            });
        }
      } catch {
        /* said on Review, where it's priced for good */
        if (alive) setLive(null);
      } finally {
        if (alive) setPricing(false);
      }
    }, 350);
    return () => {
      alive = false;
      window.clearTimeout(id);
    };
  }, [account.id, from, pqFrom, toOk, toTrim, valueWei, feeOk, priceKey, notReadyKind]);

  // Max, or a part of it (½, ¼): what the account can send to this recipient at this fee
  const max = async (part = 1) => {
    if (!toOk || !feeOk) return;
    const asked = account.id;
    setBusy("max");
    setError(null);
    try {
      const q = pqFrom ? await api.pqQuote(account.id, toTrim, "1", price()) : null;
      const most = q ? q.maxValueWei : (await api.walletQuote(from, toTrim, "0", price())).maxValueWei;
      if (current.current === asked) {
        const shown = formatUnits((BigInt(most) / BigInt(part)).toString(), LAX_DECIMALS);
        set.setAmount(shown);
        setHeld(
          q && part === 1 && BigInt(q.committedWei || "0") > 0n
            ? { amount: shown, committedWei: q.committedWei }
            : null,
        );
      }
    } catch (e) {
      if (current.current === asked) setError(walletError(e, t));
    } finally {
      setBusy(null);
    }
  };

  const review = async () => {
    if (!ready || (payReq && requestExpired(payReq))) return;
    setBusy("quote");
    setError(null);
    const value = valueWei!.toString();
    const asked = account.id;
    try {
      if (pqFrom) {
        const gasPriceWei = price();
        const quote = await api.pqQuote(account.id, toTrim, value, gasPriceWei);
        if (current.current === asked)
          onPQReview({
            from: account,
            to: toTrim,
            valueWei: value,
            gasPriceWei,
            quote,
            request: payReq?.request ? payReq : undefined,
          });
      } else {
        const quote = await api.walletQuote(from, toTrim, value, price());
        if (current.current === asked) onQuote(quote);
      }
    } catch (e) {
      if (current.current === asked) setError(walletError(e, t));
    } finally {
      setBusy(null);
    }
  };

  return (
    <form
      className="flex flex-col gap-5"
      onSubmit={(e) => {
        e.preventDefault();
        review();
      }}
    >
      {/* The amount, large, as the page's subject */}
      <GlowCard {...stagger} wash>
        <div className="flex flex-col items-center gap-3 py-4">
          <motion.label
            variants={STAGGER.item}
            htmlFor={amountId}
            className="text-sm font-medium text-muted-foreground"
          >
            {t("wallet.send.amount")}
          </motion.label>
          <BigAmount id={amountId} value={amount} onChange={set.setAmount} readOnly={locked} />
          <motion.div variants={STAGGER.item} className="flex">
            {locked ? (
              <span className="flex items-center gap-1.5 text-sm text-muted-foreground">
                <Lock className="size-3.5" />
                {t("payreq.pay.locked")}
              </span>
            ) : amount && valueWei === null ? (
              <span className="text-sm text-critical-ink" role="alert">
                {t("wallet.err.badAmount")}
              </span>
            ) : (
              // Max (the balance beside it, to see what it is) and its half and quarter, as capsules
              <span className="flex gap-1.5">
                <button
                  type="button"
                  className="btn btn-flat btn-sm rounded-full px-4 tabular-nums"
                  onClick={() => max(1)}
                  disabled={!toOk || !!notReady || busy !== null}
                >
                  {busy === "max" && <Loader2 className="size-3 animate-spin" />}
                  {t("wallet.send.max")}
                  {shownBalance && (
                    <span className="text-muted-foreground">· {grouped(formatLax(shownBalance, 2))}</span>
                  )}
                </button>
                {[2, 4].map((part) => (
                  <Tooltip key={part} content={t(part === 2 ? "wallet.send.half" : "wallet.send.quarter")}>
                    <button
                      type="button"
                      className="btn btn-flat btn-sm rounded-full px-3.5"
                      aria-label={t(part === 2 ? "wallet.send.half" : "wallet.send.quarter")}
                      onClick={() => max(part)}
                      disabled={!toOk || !!notReady || busy !== null}
                    >
                      {part === 2 ? "½" : "¼"}
                    </button>
                  </Tooltip>
                ))}
              </span>
            )}
          </motion.div>
          {/* Max came out below the balance: what waiting payments hold back */}
          {held && held.amount === amount && account.kind === "pq" && (
            <span className="max-w-md text-center text-sm text-muted-foreground">
              {t("pq.send.maxHeld", { amount: formatLax(held.committedWei, 6) })}
            </span>
          )}
        </div>
      </GlowCard>

      {/* The request it pays; why it can't go yet, and what went wrong reviewing it: a banner each */}
      <Banners>
        {payReq && <PayRequestRows request={payReq} onClear={payRequest.onClear} />}
        {payRequest.error && (
          <CardRow tone="critical" icon={OctagonAlert} title={t("payreq.pay.readFailed")} desc={payRequest.error} />
        )}
        {notReady?.kind === "stopped" && <NodeOffRow desc={t("wallet.send.connectHint")} />}
        {notReady?.kind === "syncing" && (
          <CardRow tone="info" icon={RefreshCw} title={t("wallet.send.syncingTitle")} desc={t("wallet.err.syncing")} />
        )}
        {notReady?.kind === "noPeers" && (
          <CardRow tone="info" icon={Radar} title={t("wallet.send.noPeersTitle")} desc={t("wallet.err.noPeers")} />
        )}
        {error && <CardRow tone="critical" icon={OctagonAlert} title={t("wallet.send.quoteFailed")} desc={error} />}
      </Banners>

      {/* Who it goes to: those it last paid as people to pick, then the one picked, or the field for anyone else */}
      <section className="flex flex-col gap-2">
        {/* The field's label (its name to assistive technology), as Field's was */}
        <label htmlFor={toId} className="px-1 text-sm font-medium text-muted-foreground">
          {t("wallet.send.to")}
        </label>
        {locked ? (
          <Panel className="p-3">
            <LockedRecipient id={toId} address={toTrim} />
          </Panel>
        ) : (
          <>
            <QuickRecipients
              from={from}
              view={view}
              value={toOk ? toTrim : ""}
              onPick={set.setTo}
              onOther={() => set.setTo("")}
            />
            <Panel className="overflow-hidden">
              <AnimatePresence mode="popLayout" initial={false}>
                {toOk ? (
                  <motion.div key="picked" {...SWAP}>
                    <PickedRecipient address={toTrim} onChange={() => set.setTo("")} />
                  </motion.div>
                ) : (
                  <motion.div key="field" {...SWAP} className="p-3">
                    <RecipientInput
                      id={toId}
                      value={to}
                      // A payment link pasted in is read as one, not taken for an address
                      onChange={(v) => (looksLikePayURI(v) ? payRequest.onPaste(v.trim()) : set.setTo(v))}
                      from={from}
                      view={view}
                    />
                  </motion.div>
                )}
              </AnimatePresence>
            </Panel>
            {toTrim && !toOk && !looksLikeName(toTrim) ? (
              <p className="px-1 text-sm text-critical-ink" role="alert">
                {t("wallet.err.badRecipient")}
              </p>
            ) : (
              !toOk && <p className="px-1 text-sm text-muted-foreground">{t("wallet.send.toHint")}</p>
            )}
          </>
        )}
      </section>

      {/* What the network takes */}
      <section className="flex flex-col gap-2">
        <h3 className="px-1 text-sm font-medium text-muted-foreground">{t("wallet.send.fee")}</h3>
        <Panel className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2 p-3">
          <FeeSwitch id={feeId} mode={feeMode} onMode={set.setFeeMode} gwei={gwei} onGwei={set.setGwei} />
          {feeMode === "suggested" && suggestedWei && (
            <span className="pr-1 text-sm text-muted-foreground tabular-nums">
              {t("wallet.send.feeRateValue", { price: formatGwei(suggestedWei) })}
            </span>
          )}
        </Panel>
        <p className="px-1 text-sm text-muted-foreground">
          {feeMode === "suggested" ? t("wallet.send.feeSuggested") : t("wallet.send.feeCustom")}
        </p>
      </section>

      {/* Where it comes from, and what it comes to, as it's typed */}
      <Rows as="dl">
        <Property label={t("wallet.send.from")}>
          {/* Only those that can send: a quantum-safe account once it's activated */}
          <span className="-my-1.5 flex min-w-0 justify-end">
            <AccountSelect balanceWei={view?.balanceWei || undefined} only={canSend} compact />
          </span>
        </Property>
        <Property label={t("wallet.review.fee")}>
          <Repricing on={pricing && !!live}>
            {live
              ? `${live.upTo ? `${t("wallet.send.upTo")} ` : ""}${grouped(formatUnits(live.fee, LAX_DECIMALS))} LAX`
              : "—"}
          </Repricing>
        </Property>
        <Property label={t("wallet.review.total")}>
          <Repricing on={pricing && !!live}>
            <span className="font-semibold text-foreground">
              {live ? `${grouped(formatUnits(live.total, LAX_DECIMALS))} LAX` : "—"}
            </span>
          </Repricing>
        </Property>
        <Property label={t("wallet.review.left")}>
          <Repricing on={pricing && !!live}>
            {!live ? (
              "—"
            ) : live.left === null ? (
              <span className="text-critical-ink">{t("wallet.review.insufficientTitle")}</span>
            ) : (
              `${grouped(formatUnits(live.left, LAX_DECIMALS))} LAX`
            )}
          </Repricing>
        </Property>
      </Rows>

      <SendButton notReady={notReady} ready={ready} busy={busy !== null} />
    </form>
  );
}

/**
 * ReviewAmount is what leaves the account, large, at the head of the
 * review's card.
 */
export function ReviewAmount({ valueWei }: { valueWei: string }) {
  const t = useT();
  return (
    <div className="flex flex-col items-center gap-1">
      <span className="text-sm font-medium text-muted-foreground">{t("wallet.review.title")}</span>
      <span className="flex items-baseline gap-2.5">
        <span className="bg-gradient-to-br from-foreground via-foreground to-[var(--app-brand)] bg-clip-text text-6xl font-semibold tracking-tight text-transparent tabular-nums">
          {formatUnits(valueWei, LAX_DECIMALS)}
        </span>
        <span className="text-3xl font-medium text-muted-foreground">LAX</span>
      </span>
    </div>
  );
}

/**
 * ReviewRecipient is exactly where a send goes, under its amount: one of
 * the wallet's accounts or a contact by its name, with what it is beside
 * it and its whole address under it to check; any other address in full,
 * with the reminder to check it.
 */
export function ReviewRecipient({ address }: { address: string }) {
  const t = useT();
  const { byAddress } = useContacts();
  const { info } = useWallet();
  const quantumSafe = useQuantumSafe([address], info?.accounts);
  // Named where the wallet knows it: one of its own accounts first, as Sent names it, else a contact
  const own = info?.accounts.find((a) => sameAddress(a.address, address));
  const named =
    own && info
      ? { name: accountLabel(own, info.accounts, t), kind: t("wallet.review.ownAccount") }
      : (() => {
          const c = byAddress(address);
          return c ? { name: c.name, kind: t("wallet.review.contact") } : null;
        })();
  return (
    <div className="flex w-full max-w-2xl flex-col items-center gap-2">
      <span className="flex items-center gap-2 text-sm text-muted-foreground">
        <ArrowDown className="size-3.5" />
        {t("wallet.send.to")}
      </span>
      {named ? (
        // One of the wallet's accounts or a contact: its name is what to
        // recognise, what it is beside it, its whole address under it to check
        <span className="flex items-center gap-3.5 rounded-2xl bg-muted px-5 py-3.5">
          <AddressAvatar address={address} size={40} />
          <span className="flex min-w-0 flex-col items-start gap-0.5">
            <span className="flex max-w-full items-center gap-2">
              <span className="truncate text-2xl font-semibold tracking-tight">{named.name}</span>
              <Pill tone="brand" className="shrink-0">
                {named.kind}
              </Pill>
              {quantumSafe(address) && <QuantumSafeBadge />}
            </span>
            <Address value={address} className="text-left text-sm text-muted-foreground" />
          </span>
        </span>
      ) : (
        <>
          <span className="flex items-center gap-3 rounded-2xl bg-muted px-4 py-3">
            <AddressAvatar address={address} size={28} />
            <Address value={address} className="text-left text-[15px] leading-relaxed" />
            {quantumSafe(address) && <QuantumSafeBadge />}
          </span>
          <span className="text-sm text-muted-foreground">{t("wallet.review.checkAddress")}</span>
        </>
      )}
    </div>
  );
}

function Review({
  payRequest,
  quote,
  label,
  watchOnly,
  hardware,
  onBack,
  onSent,
  onRequest,
}: {
  quote: SendQuote;
  label: string;
  watchOnly: boolean;
  /** The kind of device that signs, once the user confirms on it, for a hardware wallet's account. */
  hardware?: HardwareKind;
  onBack: () => void;
  onSent: (tx: SentTx) => void;
  onRequest: (r: SigningRequest) => void;
  /** The payment request it pays, whose recipient and amount it is. */
  payRequest?: PayURI;
}) {
  const t = useT();
  const [memo, setMemo] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // A watch-only account signs elsewhere: the review makes its request
  const makeRequest = async () => {
    setBusy(true);
    setError(null);
    try {
      onRequest(
        await api.offlineBuildRequest({
          from: quote.from,
          to: quote.to,
          valueWei: quote.valueWei,
          gasPriceWei: quote.gasPriceWei,
          gasLimit: quote.gasLimit,
          memo,
        }),
      );
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const price = BigInt(quote.gasPriceWei);
  const suggested = BigInt(quote.suggestedPriceWei);
  const dear = suggested > 0n && price > suggested * 3n;

  const send = async () => {
    // A request expired while its review was open: never paid (§9.3)
    if (payRequest && requestExpired(payRequest)) {
      setError(t("payreq.err.expired"));
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const tx = await api.walletSend({
        from: quote.from,
        to: quote.to,
        valueWei: quote.valueWei,
        gasPriceWei: quote.gasPriceWei,
        gasLimit: quote.gasLimit,
        // A request delivered here: paying it moves it on, and the backend checks it's exactly that
        payFor: payRequest?.incoming ? { id: payRequest.id, sender: payRequest.inbox } : undefined,
      });
      onSent(tx);
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-5">
      {/* What leaves the account, large, and exactly where it goes, under its tile: spinning while it's signed and sent */}
      <GlowCard wash>
        <div className="flex flex-col items-center gap-5 py-2 text-center">
          <StatusTile status={busy ? "pending" : "sent"} />
          <ReviewAmount valueWei={quote.valueWei} />
          <ReviewRecipient address={quote.to} />
        </div>
      </GlowCard>

      {/* What to know before it goes, and what went wrong sending it: a banner each */}
      <Banners>
        {payRequest && <PayRequestRows request={payRequest} />}
        {!quote.sufficient && (
          <CardRow
            tone="critical"
            icon={OctagonAlert}
            title={t("wallet.review.insufficientTitle")}
            desc={t("wallet.err.insufficient")}
          />
        )}
        {dear && (
          <CardRow
            tone="warn"
            icon={TriangleAlert}
            title={t("wallet.review.dearTitle")}
            desc={t("wallet.review.dear", { price: formatGwei(quote.suggestedPriceWei) })}
          />
        )}
        {quote.toContract && (
          <CardRow
            tone="warn"
            icon={TriangleAlert}
            title={t("wallet.review.toContractTitle")}
            desc={t("wallet.review.toContract")}
          />
        )}
        {quote.toSelf && (
          <CardRow tone="info" icon={Info} title={t("wallet.review.toSelfTitle")} desc={t("wallet.review.toSelf")} />
        )}
        {/* The device it signs on: how it stands until it's ready, then what to check on it */}
        {hardware && !busy && <HardwareReady kind={hardware} active flat />}
        {hardware && busy && (
          <CardRow
            tone="info"
            icon={Usb}
            title={t("hardware.confirm.title", { device: DEVICE_NAME[hardware] })}
            desc={t("hardware.confirm.tx", { device: DEVICE_NAME[hardware] })}
          />
        )}
        {error && (
          <CardRow
            tone="critical"
            icon={OctagonAlert}
            title={watchOnly ? t("wallet.review.requestFailed") : t("wallet.review.sendFailed")}
            desc={error}
          />
        )}
      </Banners>

      <Rows as="dl">
        <Property label={t("wallet.send.from")}>
          <AddressAvatar address={quote.from} size={20} />
          <span className="truncate">{label}</span>
        </Property>
        <Property label={t("wallet.review.fee")}>{grouped(formatUnits(quote.feeWei, LAX_DECIMALS))} LAX</Property>
        <Property label={t("wallet.review.total")}>
          <span className="font-semibold text-foreground">
            {grouped(formatUnits(quote.totalWei, LAX_DECIMALS))} LAX
          </span>
        </Property>
        {/* What the account holds once it's gone */}
        {quote.sufficient && (
          <Property label={t("wallet.review.left")}>
            {grouped(formatUnits((BigInt(quote.balanceWei) - BigInt(quote.totalWei)).toString(), LAX_DECIMALS))} LAX
          </Property>
        )}
      </Rows>
      <TechnicalDetails>
        <Rows as="dl">
          <Property label={t("wallet.review.feeHow")}>
            {t("wallet.review.feeDetail", { gas: formatInt(quote.gasLimit), price: formatGwei(quote.gasPriceWei) })}
          </Property>
        </Rows>
      </TechnicalDetails>

      <form
        className="flex flex-col gap-5"
        onSubmit={(e) => {
          e.preventDefault();
          if (watchOnly) {
            if (quote.sufficient && !busy) makeRequest();
          } else if (quote.sufficient && !busy) send();
        }}
      >
        {watchOnly && (
          <Panel className="p-4">
            <Field label={t("offline.memo")} hint={t("offline.send.memoHint")}>
              {(id) => (
                <input
                  id={id}
                  className="input"
                  value={memo}
                  maxLength={200}
                  placeholder={t("offline.send.memoPlaceholder")}
                  onChange={(e) => setMemo(e.target.value)}
                  autoFocus
                />
              )}
            </Field>
          </Panel>
        )}
        <div className="flex justify-center gap-3">
          <button
            type="button"
            className="btn btn-secondary btn-lg min-w-36 rounded-full"
            onClick={onBack}
            disabled={busy}
          >
            <ArrowLeft className="size-4" />
            {t("common.back")}
          </button>
          {watchOnly ? (
            <button
              type="submit"
              className="btn btn-primary btn-lg min-w-56 rounded-full"
              disabled={busy || !quote.sufficient}
            >
              {busy ? <Loader2 className="size-4 animate-spin" /> : <QrCode className="size-4" />}
              {t("offline.send.cta")}
            </button>
          ) : (
            <button
              type="submit"
              className="btn btn-primary btn-lg min-w-56 rounded-full"
              disabled={busy || !quote.sufficient}
              autoFocus
            >
              {busy ? <Loader2 className="size-4 animate-spin" /> : <SendIcon className="size-4" />}
              {hardware
                ? t(busy ? "hardware.send.busy" : "hardware.send.cta", { device: DEVICE_NAME[hardware] })
                : busy
                  ? t("wallet.review.signing")
                  : t("wallet.review.cta")}
            </button>
          )}
        </div>
      </form>
    </div>
  );
}

/**
 * Sent confirms a send as the assistant bar confirms one an assistant asked
 * for, laid out for the page: the check drawing itself in, what left, where
 * to, and the transaction itself. It stays until the user leaves it: a
 * page that left by itself would take the hash away from someone still
 * reading or copying it (WCAG 2.2.1).
 */
function Sent({ tx, quote }: { tx: SentTx; quote: SendQuote }) {
  const t = useT();
  return (
    <SentLayout
      title={t("wallet.sent.title")}
      desc={t("wallet.sent.desc", { amount: formatUnits(quote.valueWei, LAX_DECIMALS) })}
      wait={t("wallet.sent.wait")}
    >
      <Rows as="dl" className="w-full text-left">
        <SentTo address={quote.to} />
        <SentHash hash={tx.hash} />
      </Rows>
      <TechnicalDetails className="mt-3">
        <Rows as="dl" className="w-full text-left">
          <Property label={t("wallet.sent.nonce")}>{formatInt(tx.nonce)}</Property>
        </Rows>
      </TechnicalDetails>
    </SentLayout>
  );
}

/** SentTo is where a send went, in the Sent step's list: the address, named where the wallet knows it. */
export function SentTo({ address }: { address: string }) {
  const t = useT();
  const { byAddress } = useContacts();
  const { info } = useWallet();
  const own = info?.accounts.find((a) => sameAddress(a.address, address));
  const toName = own && info ? accountLabel(own, info.accounts, t) : byAddress(address)?.name;
  return (
    <Property label={t("wallet.send.to")} mono>
      <GroupedAddress address={address} className="truncate" />
      {toName && <span className="shrink-0 font-sans text-muted-foreground">{toName}</span>}
    </Property>
  );
}

/** SentHash is the transaction a send went out in, to copy. */
export function SentHash({ hash }: { hash: string }) {
  const t = useT();
  return (
    <Property label={t("wallet.sent.hash")} mono>
      <span className="selectable truncate">{hash}</span>
      <CopyButton value={hash} className="-my-1 -mr-2" />
    </Property>
  );
}

/**
 * SentLayout is the Sent step's frame: the check drawing itself in, what
 * happened and what comes next, the details (children), and Done, back to
 * the Overview.
 */
export function SentLayout({
  title,
  desc,
  wait,
  children,
}: {
  title: string;
  desc: string;
  wait: string;
  children?: ReactNode;
}) {
  const t = useT();
  const navigate = useNavigate();
  return (
    <div className="mx-auto flex max-w-2xl flex-col items-center gap-6 pt-10 text-center">
      <span className="scale-150">
        <DrawnCheck />
      </span>
      <motion.div
        className="flex flex-col items-center gap-2"
        initial={{ opacity: 0, y: 6 }}
        animate={{ opacity: 1, y: 0, transition: { ...SPRING, delay: 0.15 } }}
      >
        <h2 className="text-3xl font-semibold tracking-tight">{title}</h2>
        <p className="text-lg">{desc}</p>
        <p className="max-w-md text-muted-foreground">{wait}</p>
      </motion.div>
      <motion.div
        className="w-full"
        initial={{ opacity: 0, y: 6 }}
        animate={{ opacity: 1, y: 0, transition: { ...SPRING, delay: 0.25 } }}
      >
        {children}
      </motion.div>
      <motion.div
        className="flex flex-col items-center gap-3"
        initial={{ opacity: 0 }}
        animate={{ opacity: 1, transition: { ...SPRING, delay: 0.35 } }}
      >
        <button type="button" className="btn btn-primary btn-lg min-w-36 rounded-full" onClick={() => navigate("/")}>
          {t("wallet.sent.done")}
        </button>
      </motion.div>
    </div>
  );
}

/** Repricing is a summary figure being priced again: dimmed, not taken away. */
function Repricing({ on, children }: { on: boolean; children: ReactNode }) {
  return <span className={`transition-opacity duration-200 ${on ? "opacity-50" : ""}`}>{children}</span>;
}

/** The recipient's row and field crossing over one another. */
const SWAP = {
  initial: { opacity: 0, y: 4 },
  animate: { opacity: 1, y: 0 },
  exit: { opacity: 0, y: -4, transition: { duration: 0.12 } },
  transition: { type: "spring", bounce: 0, visualDuration: 0.3 },
} as const;

/** How many people the quick recipients offer. */
const QUICK = 6;

/**
 * QuickRecipients are who the account is likely paying, as a phone's share
 * sheet offers people: those it last sent to, then the contacts, each its
 * avatar and name, one click to fill the recipient; the one filled ringed.
 * The field under them takes anyone else. Nothing while there's no one.
 */
function QuickRecipients({
  from,
  view,
  value,
  onPick,
  onOther,
}: {
  from: string;
  view: AddressView | null;
  value: string;
  onPick: (address: string) => void;
  /** Anyone else: the field, emptied. */
  onOther: () => void;
}) {
  const t = useT();
  const { info } = useWallet();
  const { contacts, byAddress } = useContacts();
  const people = useMemo(() => {
    const out: string[] = [];
    const add = (a: string) => {
      if (a && !sameAddress(a, from) && !out.some((x) => sameAddress(x, a))) out.push(a);
    };
    for (const tx of view?.transactions ?? []) {
      const a = toActivity(tx, from, false);
      if (a.kind === "out" && !a.failed && !a.cancel) add(a.other);
    }
    for (const c of contacts ?? []) add(c.address);
    return out.slice(0, QUICK);
  }, [view, from, contacts]);
  // While another account's history is read, the row stays as it was rather than collapsing and coming back
  const last = useRef<string[]>([]);
  if (view) last.current = people;
  const shown = view ? people : last.current;
  if (shown.length === 0) return null;
  const accounts = info?.accounts ?? [];
  const name = (a: string) => {
    const own = accounts.find((x) => sameAddress(x.address, a));
    return own ? accountLabel(own, accounts, t) : (byAddress(a)?.name ?? shortHex(a, 4, 3));
  };
  return (
    <div className="-mx-1 flex gap-3 overflow-x-auto px-1 pt-1 pb-0.5">
      {shown.map((a) => {
        const on = sameAddress(a, value);
        return (
          <motion.button
            key={a}
            type="button"
            whileTap={{ scale: 0.94 }}
            onClick={() => onPick(a)}
            aria-pressed={on}
            className="flex w-16 shrink-0 flex-col items-center gap-1.5 text-xs"
          >
            <span
              className={`rounded-full p-0.5 transition-shadow duration-200 ${
                on ? "shadow-[0_0_0_2px_var(--color-surface),0_0_0_4px_var(--app-brand)]" : ""
              }`}
            >
              <AddressAvatar address={a} size={40} />
            </span>
            <span
              className={`w-full truncate text-center ${on ? "font-medium text-foreground" : "text-muted-foreground"}`}
            >
              {name(a)}
            </span>
          </motion.button>
        );
      })}
      <motion.button
        type="button"
        whileTap={{ scale: 0.94 }}
        onClick={onOther}
        className="flex w-16 shrink-0 flex-col items-center gap-1.5 text-xs text-muted-foreground"
      >
        <span className="p-0.5">
          <span className="grid size-10 place-items-center rounded-full border-[1.5px] border-dashed border-border-strong">
            <Plus className="size-4" />
          </span>
        </span>
        <span className="w-full truncate text-center">{t("wallet.send.other")}</span>
      </motion.button>
    </div>
  );
}

/**
 * PickedRecipient is the recipient once one's picked or typed, as a row:
 * its avatar (marked when the wallet knows it: a contact or one of its
 * accounts), its name over its whole address grouped, or the address over
 * what's known of it; Change empties it for another.
 */
export function PickedRecipient({
  address,
  onChange,
  hint,
}: {
  address: string;
  onChange: () => void;
  /** What's said of an address the wallet doesn't know, if not Send's reminder to check it. */
  hint?: ReactNode;
}) {
  const t = useT();
  const { info } = useWallet();
  const { byAddress } = useContacts();
  const accounts = info?.accounts ?? [];
  const own = accounts.find((x) => sameAddress(x.address, address));
  const name = own ? accountLabel(own, accounts, t) : byAddress(address)?.name;
  return (
    <div className="flex items-center gap-3.5 px-4 py-3">
      <span className="relative shrink-0">
        <AddressAvatar address={address} size={36} />
        {name && (
          <span className="absolute -right-1 -bottom-1 grid size-4 place-items-center rounded-full bg-good text-white ring-2 ring-surface">
            <Check className="size-2.5" strokeWidth={3.5} />
          </span>
        )}
      </span>
      <div className="@container min-w-0 flex-1">
        {name ? (
          <>
            <div className="truncate font-semibold">{name}</div>
            <GroupedAddress address={address} className="block truncate text-sm text-muted-foreground" />
          </>
        ) : (
          <>
            <GroupedAddress address={address} className="block truncate text-[15px]" />
            <div className="truncate text-sm text-muted-foreground">{hint ?? <RecipientHint address={address} />}</div>
          </>
        )}
      </div>
      <button type="button" className="btn btn-tinted btn-sm shrink-0 rounded-full" onClick={onChange}>
        {t("wallet.send.change")}
      </button>
    </div>
  );
}

/** Whether a recipient typed so far is a name to look up, not an address being pasted. */
function looksLikeName(s: string): boolean {
  return !/^0x[0-9a-f]*$/i.test(s);
}

/** How many recent counterparties the list offers. */
const RECENT = 8;

type SuggestionTab = "recent" | "contacts" | "mine";
const TAB_NAME: Record<SuggestionTab, string> = {
  recent: "wallet.send.recent",
  contacts: "nav.contacts",
  mine: "wallet.send.mine",
};

/** A suggestion in the recipient's list: an address, named where the wallet knows it. */
type Suggestion = {
  address: string;
  name?: string;
  /** Whether it is in the contacts: a contact goes by its name alone, as the From field's account does. */
  contact?: boolean;
  /** For a recent one: which way it went, and when (0 while in the pool). */
  recent?: { kind: "in" | "out"; time: number };
};

/**
 * RecipientInput is the recipient's address, with what to pick it from
 * listed under it as the field is focused, on tabs: the addresses this
 * account last sent to or received from, the contacts (recently sent to
 * first, then favourites), and the wallet's other accounts, where it has
 * any. Recent shows first while it
 * has anything to show, until a tab is chosen. Typing a name, part of an
 * address or a note narrows both. Arrow keys move through the list,
 * Enter picks, Escape closes.
 */
export function RecipientInput({
  id,
  value,
  onChange,
  from,
  view,
  autoFocus = true,
  placeholder,
}: {
  id: string;
  value: string;
  onChange: (v: string) => void;
  /** The sending account, left out of the wallet's own. */
  from: string;
  /** The sending account's activity, for its recent counterparties. */
  view: AddressView | null;
  /** Focused as the page arrives: Send's subject, not a field further down another form. */
  autoFocus?: boolean;
  placeholder?: string;
}) {
  const t = useT();
  const ago = useAgo();
  const { contacts, byAddress } = useContacts();
  const { info } = useWallet();
  const [open, setOpen] = useState(false);
  const [active, setActive] = useState(0);
  const field = useRef<HTMLInputElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  // The field is focused as the page arrives: the list waits for the user's own focus
  const ready = useRef(false);
  useEffect(() => {
    ready.current = true;
  }, []);
  const listId = useId();
  const stagger = useStagger();

  const q = value.trim().toLowerCase();
  // The wallet's accounts but the one sending, in Settings' order: whether
  // there are any decides the tab, before what's typed narrows them
  // A quantum-safe account not yet activated can't receive
  const others = useMemo(
    () => (info?.accounts ?? []).filter((a) => canReceive(a) && !sameAddress(a.address, from)),
    [info, from],
  );
  const { recent, book, mine } = useMemo(() => {
    // A complete address needs no suggestions
    if (isAddress(q)) return { recent: [], book: [], mine: [] };
    const nameOf = (address: string) => {
      const contact = byAddress(address);
      if (contact) return contact.name;
      const own = info?.accounts.find((a) => sameAddress(a.address, address));
      return own && info ? accountLabel(own, info.accounts, t) : undefined;
    };
    const matches = (s: Suggestion, note = "") =>
      !q ||
      s.address.toLowerCase().includes(q) ||
      !!s.name?.toLowerCase().includes(q) ||
      note.toLowerCase().includes(q);

    // The account's last counterparties in transfers, newest first, each once
    const recent: Suggestion[] = [];
    if (view) {
      const seen = new Set<string>();
      for (const tx of [...view.pending, ...view.transactions]) {
        let out: boolean;
        let other: string;
        if (("pq" in tx && tx.pq) || ("paid" in tx && tx.paid?.length)) {
          // A quantum-safe account's payment, or one it paid: who it's with is
          // in its events (the transaction is its submitter's), as its row says
          const a = toActivity(tx, view.address, false);
          if (a.failed || a.cancel || a.pq?.activated || (a.kind !== "in" && a.kind !== "out")) continue;
          out = a.kind === "out";
          other = a.other;
        } else {
          if (tx.kind !== "transfer" || ("failed" in tx && tx.failed)) continue;
          out = sameAddress(tx.from, view.address);
          other = out ? tx.to : tx.from;
        }
        if (!other || sameAddress(other, view.address) || seen.has(other.toLowerCase())) continue;
        seen.add(other.toLowerCase());
        const s = {
          address: other,
          name: nameOf(other),
          contact: !!byAddress(other),
          recent: { kind: out ? "out" : "in", time: tx.timestamp },
        } as const;
        if (matches(s)) recent.push(s);
        if (recent.length === RECENT) break;
      }
    }
    const book = [...(contacts ?? [])]
      .sort(
        (a, b) =>
          b.lastSentAt - a.lastSentAt || Number(b.favorite) - Number(a.favorite) || a.name.localeCompare(b.name),
      )
      .filter((c) => matches(c, c.note))
      .map((c): Suggestion => ({ address: c.address, name: c.name, contact: true }));
    const mine = others
      .map((a): Suggestion => ({ address: a.address, name: info ? accountLabel(a, info.accounts, t) : undefined }))
      .filter((s) => matches(s));
    return { recent, book, mine };
  }, [contacts, byAddress, info, others, view, q, t]);
  const [chosen, setChosen] = useState<SuggestionTab | null>(null);
  const tab: SuggestionTab = chosen ?? (recent.length > 0 ? "recent" : "contacts");
  const all = tab === "recent" ? recent : tab === "contacts" ? book : mine;
  const offered = recent.length + book.length + mine.length;
  // Which are quantum-safe accounts, badged: the wallet's own by their kind, anyone's by the chain
  const toContact = isAddress(value.trim()) ? byAddress(value.trim()) : undefined;
  const quantumSafe = useQuantumSafe(
    [...recent, ...book].map((s) => s.address).concat(toContact ? [toContact.address] : []),
    info?.accounts,
  );
  // Open while any tab has something to offer; a tab with nothing says so
  const showing = open && offered > 0;

  const pos = usePopup(showing, setOpen, field, menu);

  useEffect(() => setActive(0), [q, tab]);
  // The row the keys reach scrolls into view
  useEffect(() => {
    if (showing) document.getElementById(`${listId}-${active}`)?.scrollIntoView({ block: "nearest" });
  }, [showing, active, listId]);

  const pick = (address: string) => {
    onChange(address);
    setOpen(false);
    setEditing(false);
  };

  // A contact's address shows as the contact, by name, as the From field
  // shows its account; clicked, it opens to its address to change
  const [editing, setEditing] = useState(false);
  useEffect(() => {
    if (!editing) return;
    field.current?.focus();
    field.current?.select();
  }, [editing]);

  // Each row as the From list draws an account: its avatar, its name over
  // its short address, and on the right, for a recent one, when
  const row = (s: Suggestion, i: number) => (
    <motion.li key={s.address} role="presentation" variants={POPUP_ROW}>
      <button
        id={`${listId}-${i}`}
        type="button"
        role="option"
        tabIndex={-1}
        aria-selected={i === active}
        data-active={i === active || undefined}
        onMouseEnter={() => setActive(i)}
        // The field keeps its focus, so picking leaves the caret there
        onMouseDown={(e) => e.preventDefault()}
        onClick={() => pick(s.address)}
        className="menu-item relative w-full gap-2.5 py-2"
      >
        <AddressAvatar address={s.address} size={28} />
        {/* A contact by its name alone; any other address in full where the row
            has room for it, shortened where it hasn't */}
        <span className="@container flex min-w-0 flex-1 flex-col">
          <span className="flex min-w-0 items-center gap-1.5">
            <span className="truncate font-medium">
              {s.name ?? (s.recent ? t(`wallet.kind.${s.recent.kind}`) : shortHex(s.address, 8, 6))}
            </span>
            {s.contact && <ContactMark />}
            {quantumSafe(s.address) && <QuantumSafeBadge className="h-4 px-1.5 text-[10px]" />}
          </span>
          {!s.contact && (
            <>
              <span className="hidden truncate text-xs text-muted-foreground @sm:block">
                <GroupedAddress address={s.address} />
              </span>
              <span className="flex @sm:hidden">
                <ShortAddress address={s.address} />
              </span>
            </>
          )}
        </span>
        {s.recent && (
          <span className="shrink-0 text-sm text-muted-foreground tabular-nums">
            {s.recent.time ? ago(s.recent.time) : t("wallet.pending")}
          </span>
        )}
      </button>
    </motion.li>
  );

  if (toContact && !editing) {
    return (
      // As tall as the From field above it (h-11), the contact drawn as its account is
      <div className="input flex h-11 items-center gap-1 pr-1.5">
        <button
          id={id}
          type="button"
          onClick={() => setEditing(true)}
          className="flex h-full min-w-0 flex-1 items-center gap-3 text-left"
        >
          <AddressAvatar address={toContact.address} size={28} />
          <span className="truncate font-medium">{toContact.name}</span>
          <ContactMark />
          {quantumSafe(toContact.address) && <QuantumSafeBadge className="h-4 px-1.5 text-[10px]" />}
        </button>
        <Tooltip content={t("common.clear")}>
          <button
            type="button"
            className="btn btn-ghost btn-sm btn-icon size-6"
            onClick={() => {
              onChange("");
              setEditing(true);
            }}
            aria-label={t("common.clear")}
          >
            <X className="size-3.5" />
          </button>
        </Tooltip>
      </div>
    );
  }

  return (
    <>
      <input
        ref={field}
        id={id}
        className="input h-11 font-mono"
        placeholder={placeholder ?? ((contacts?.length ?? 0) > 0 ? t("wallet.send.toPlaceholder") : "0x…")}
        value={value}
        onChange={(e) => {
          onChange(e.target.value);
          setOpen(true);
        }}
        onFocus={() => ready.current && setOpen(true)}
        onClick={() => setOpen(true)}
        // Tabbing on closes it, and a contact's address shows as the contact again
        onBlur={(e) => {
          if (menu.current?.contains(e.relatedTarget as Node)) return;
          setOpen(false);
          setEditing(false);
        }}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            // Only the list closes, not what it sits in
            if (showing) {
              e.preventDefault();
              e.stopPropagation();
            }
            setOpen(false);
            return;
          }
          if (!showing) {
            if (e.key === "ArrowDown" && offered > 0) {
              e.preventDefault();
              setOpen(true);
            }
            return;
          }
          // A tab with nothing on it has nothing to move through or pick
          if (all.length === 0) return;
          if (e.key === "ArrowDown") {
            e.preventDefault();
            setActive((i) => (i + 1) % all.length);
          } else if (e.key === "ArrowUp") {
            e.preventDefault();
            setActive((i) => (i - 1 + all.length) % all.length);
          } else if (e.key === "Enter") {
            e.preventDefault();
            pick(all[Math.min(active, all.length - 1)].address);
          }
        }}
        role="combobox"
        aria-expanded={showing}
        aria-controls={showing ? listId : undefined}
        aria-activedescendant={showing && all.length > 0 ? `${listId}-${active}` : undefined}
        aria-autocomplete="list"
        spellCheck={false}
        autoComplete="off"
        autoFocus={autoFocus}
      />
      {/* Over the window, as the account picker's list is, so the panel can't cut it */}
      {createPortal(
        <AnimatePresence>
          {showing && (
            <motion.div
              ref={menu}
              className={`menu no-drag fixed z-[150] flex flex-col p-1.5 ${pos?.up ? "origin-bottom" : "origin-top"}`}
              // Placed by left and top (or, above the field, bottom): motion owns the transform
              style={{
                left: pos?.x ?? 0,
                ...(pos?.up ? { bottom: pos.bottom } : { top: pos?.y ?? 0 }),
                // As wide as the field, measured so too before it is placed
                width: pos?.width ?? field.current?.offsetWidth,
                visibility: pos ? "visible" : "hidden",
              }}
              {...POPUP}
              // The field keeps its focus as a tab is chosen, or the list scrolled
              onMouseDown={(e) => e.preventDefault()}
            >
              <Segmented<SuggestionTab>
                size="sm"
                className="mb-1.5 self-start"
                value={tab}
                onChange={setChosen}
                options={[
                  { value: "recent", label: t("wallet.send.recent") },
                  { value: "contacts", label: t("nav.contacts") },
                  ...(others.length > 0 ? [{ value: "mine" as const, label: t("wallet.send.mine") }] : []),
                ]}
              />
              <AnimatePresence mode="wait" initial={false}>
                {all.length > 0 ? (
                  <motion.ul
                    key={tab}
                    id={listId}
                    role="listbox"
                    aria-label={t(TAB_NAME[tab])}
                    className="flex max-h-72 flex-col gap-px overflow-y-auto"
                    {...stagger}
                    variants={POPUP_ROWS}
                    exit={{ opacity: 0, transition: FADE_OUT }}
                  >
                    {all.map((s, i) => row(s, i))}
                  </motion.ul>
                ) : (
                  <motion.p
                    key={`${tab}:empty`}
                    className="px-2 py-4 text-center text-sm text-muted-foreground"
                    initial={{ opacity: 0 }}
                    animate={{ opacity: 1, transition: FADE_IN }}
                    exit={{ opacity: 0, transition: FADE_OUT }}
                  >
                    {tab === "recent"
                      ? t(q ? "wallet.send.noRecentMatch" : "wallet.send.noRecent")
                      : tab === "contacts"
                        ? t(q ? "wallet.send.noContactMatch" : "wallet.send.noContacts")
                        : t("wallet.send.noMineMatch")}
                  </motion.p>
                )}
              </AnimatePresence>
            </motion.div>
          )}
        </AnimatePresence>,
        document.body,
      )}
    </>
  );
}

/**
 * LockedRecipient is the recipient a payment request set, in the field's
 * place: as tall as it, not to be changed. A contact by its name (never a
 * name the request's memo gives, §7.4), else the whole address to check.
 */
function LockedRecipient({ id, address }: { id: string; address: string }) {
  const t = useT();
  const { byAddress } = useContacts();
  const contact = byAddress(address);
  return (
    <div id={id} className="input flex h-11 items-center gap-3 pr-3" aria-readonly>
      <AddressAvatar address={address} size={28} />
      <span className="flex min-w-0 flex-1 items-center gap-1.5">
        {contact ? (
          <>
            <span className="truncate font-medium">{contact.name}</span>
            <ContactMark />
          </>
        ) : (
          <GroupedAddress address={address} className="truncate font-mono text-sm" />
        )}
      </span>
      <Tooltip content={t("payreq.pay.lockedTo")}>
        <Lock className="size-3.5 shrink-0 text-muted-foreground" aria-label={t("payreq.pay.lockedTo")} />
      </Tooltip>
    </div>
  );
}

/** ContactMark marks a name as a contact's, with the contacts' icon. */
function ContactMark() {
  const t = useT();
  return (
    <Tooltip content={t("contacts.inBook")}>
      <BookUser className="size-3.5 shrink-0 text-muted-foreground" aria-label={t("contacts.inBook")} />
    </Tooltip>
  );
}

/**
 * RecipientHint names the recipient once a full address is in: a contact,
 * or one of the wallet's own accounts; a quantum-safe account, anyone's,
 * badged.
 */
function RecipientHint({ address }: { address: string }) {
  const t = useT();
  const { byAddress } = useContacts();
  const { info } = useWallet();
  const quantumSafe = useQuantumSafe(address ? [address] : [], info?.accounts);
  if (!address) return <>{t("wallet.send.toHint")}</>;
  const badge = quantumSafe(address) && <QuantumSafeBadge className="h-4 px-1.5 text-[10px]" />;
  const contact = byAddress(address);
  if (contact) {
    return (
      <span className="flex items-center gap-1.5 text-good-ink">
        <Check className="size-3.5" />
        {t("contacts.recipient", { name: contact.name })}
        {badge}
      </span>
    );
  }
  const own = info?.accounts.find((a) => sameAddress(a.address, address));
  const text =
    own && info ? t("contacts.ownAccount", { name: accountLabel(own, info.accounts, t) }) : t("wallet.send.toHint");
  if (!badge) return <>{text}</>;
  return (
    <span className="flex items-center gap-1.5">
      {text}
      {badge}
    </span>
  );
}
