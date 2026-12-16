import { useEffect, useId, useState } from "react";
import { AnimatePresence, motion } from "motion/react";
import {
  ArrowLeft,
  Check,
  Copy,
  FileCheck,
  Info,
  Loader2,
  MessageSquareOff,
  OctagonAlert,
  PenLine,
  QrCode,
  ScanLine,
  Usb,
} from "lucide-react";
import { api, MessageCheck, MessageRequest, SignedMessage, walletError } from "../../lib/api";
import { DEVICE_NAME, HardwareReady } from "../../components/hardware/Device";
import { isAddress, sameAddress, shortHex } from "../../lib/format";
import { docKind, messageFileName, useOfflineMode } from "../../lib/offline";
import { useContacts } from "../../lib/contacts";
import { useWallet, accountLabel } from "../../lib/wallet";
import { STAGGER, useStagger, useStepSwap } from "../../lib/motion";
import { PAGE_WIDE } from "../../lib/layout";
import { ToolbarAccessory } from "../../lib/toolbar";
import { useT } from "../../i18n";
import { GlowCard } from "../../components/ui/GlowCard";
import { Panel, Property, Rows } from "../../components/ui/Panel";
import { CopyButton, Notice } from "../../components/ui/bits";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { Banners, CardRow } from "../../components/ui/CardRow";
import { StatusTile } from "../../components/ui/StatusTile";
import { Tooltip } from "../../components/ui/Tooltip";
import { ScanCard } from "../../components/offline/QRScanner";
import { DocCard } from "../../components/offline/parts";
import { AccountSelect } from "../Wallet/AccountSelect";
import { PickedRecipient, RecipientInput } from "../Wallet/Send";
import { GroupedAddress } from "../../components/ui/AccountParts";

/** The signer's row and field crossing over one another, as Send's recipient's. */
const SWAP = {
  initial: { opacity: 0, y: 4 },
  animate: { opacity: 1, y: 0 },
  exit: { opacity: 0, y: -4, transition: { duration: 0.12 } },
  transition: { type: "spring", bounce: 0, visualDuration: 0.3 },
} as const;
import { Steps } from "../Wallet/flow";

/** Messages are at most this many bytes, as the backend takes them (message.go). */
export const MAX_MESSAGE_BYTES = 1024;

/** The byte length of a message as it is signed: its UTF-8. */
export const messageBytes = (s: string) => new TextEncoder().encode(s).length;

/** Whether a message has a character the backend refuses: a control other than line feed and tab. */
const hasControl = (s: string) => /[\u0000-\u0008\u000b-\u001f\u007f-\u009f]/.test(s);

const messageOk = (s: string) => s.length > 0 && messageBytes(s) <= MAX_MESSAGE_BYTES && !hasControl(s);

/**
 * The message pages, laid out as Send is: the message as the page's
 * subject in a glowing card, the rest in grouped panels under it, the
 * step in the toolbar, and a finish like a sent transaction's.
 */

/**
 * SignMessagePage signs a message with the selected account, to prove it
 * controls its address. A watch-only account's message is signed on its
 * offline signer, by QR code.
 */
export function SignMessagePage() {
  const t = useT();
  const offline = useOfflineMode();
  const { info, account } = useWallet();
  const stagger = useStagger();
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<SignedMessage | null>(null);
  const [request, setRequest] = useState<MessageRequest | null>(null);
  const [scanning, setScanning] = useState(false);
  // Another account: start over
  useEffect(() => {
    setResult(null);
    setRequest(null);
    setScanning(false);
    setError(null);
  }, [account?.id]);

  const step = result ? "signed" : scanning ? "scan" : request ? "request" : "write";
  const swap = useStepSwap(step);

  if (!info) return null;
  if (!account) {
    return (
      <div className={`p-5 ${PAGE_WIDE}`}>
        <Notice tone="info">{t("wallet.noAccount")}</Notice>
      </div>
    );
  }
  const watch = account.watchOnly;

  const run = async (fn: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };
  const again = () => {
    setResult(null);
    setRequest(null);
    setScanning(false);
    setMessage("");
    setError(null);
  };

  const steps = watch
    ? [t("message.step.write"), t("offline.send.step.sign"), t("message.step.signed")]
    : [t("message.step.write"), t("message.step.signed")];
  const current = result ? steps.length : watch && request ? 1 : 0;
  // A quantum-safe account can't sign messages yet: another is picked below
  const quantumSafe = account.kind === "pq";
  const ready = messageOk(message) && (!watch || !offline) && !quantumSafe && !busy;

  return (
    <div className={`flex flex-col gap-6 p-5 ${PAGE_WIDE}`}>
      <ToolbarAccessory>
        <Steps steps={steps} current={current} />
      </ToolbarAccessory>
      <AnimatePresence mode="wait">
        <motion.div key={step} {...swap} className="flex flex-col gap-5">
          {result ? (
            <Signed signed={result} onAgain={again} />
          ) : scanning && request ? (
            <ScanPanel
              title={t("message.scanSigned")}
              desc={t("message.scanSignedDesc")}
              error={error}
              onBack={() => setScanning(false)}
              onScan={(text) =>
                run(async () => {
                  const r = await api.messageReviewSigned(text);
                  if (r.id.toLowerCase() !== request.id.toLowerCase() || !sameAddress(r.address, request.from)) {
                    throw new Error(t("message.err.otherRequest", { fingerprint: r.fingerprint }));
                  }
                  if (!r.valid) throw new Error(t("message.err.invalid"));
                  setResult(r);
                })
              }
            />
          ) : request ? (
            <>
              <DocCard
                doc={request.doc}
                fingerprint={request.fingerprint}
                fileName={messageFileName("request", request.fingerprint)}
                title={t("message.requestTitle")}
                desc={t("message.requestDesc")}
              />
              <div className="flex justify-center gap-3">
                <button
                  type="button"
                  className="btn btn-secondary btn-lg min-w-36 rounded-full"
                  onClick={() => setRequest(null)}
                >
                  <ArrowLeft className="size-4" />
                  {t("common.back")}
                </button>
                <button
                  type="button"
                  className="btn btn-primary btn-lg min-w-64 rounded-full"
                  onClick={() => setScanning(true)}
                >
                  <ScanLine className="size-4" />
                  {t("message.scanSigned")}
                </button>
              </div>
            </>
          ) : (
            <form
              className="flex flex-col gap-5"
              onSubmit={(e) => {
                e.preventDefault();
                if (!ready) return;
                if (watch) run(async () => setRequest(await api.messageBuildRequest(account.address, message)));
                else
                  run(async () => {
                    setResult(await api.messageSign(account.address, message));
                  });
              }}
            >
              {/* The message, as the page's subject, typed straight onto its card */}
              <GlowCard {...stagger} wash>
                <MessageInput value={message} onChange={setMessage} autoFocus />
              </GlowCard>

              {/* What signing means, the device it's signed on, and what went wrong signing it: a banner each */}
              <Banners>
                <CardRow tone="warn" icon={Info} title={t("message.cautionTitle")} desc={t("message.caution")} />
                {quantumSafe && (
                  <CardRow
                    tone="info"
                    icon={MessageSquareOff}
                    title={t("pq.create.fact3")}
                    desc={t("pq.create.fact3Desc")}
                  />
                )}
                {account.hardware && !busy && <HardwareReady kind={account.hardware} active flat />}
                {account.hardware && busy && (
                  <CardRow
                    tone="info"
                    icon={Usb}
                    title={t("hardware.confirm.title", { device: DEVICE_NAME[account.hardware] })}
                    desc={t("hardware.confirm.message", { device: DEVICE_NAME[account.hardware] })}
                  />
                )}
                {error && (
                  <CardRow
                    tone="critical"
                    icon={OctagonAlert}
                    title={watch ? t("wallet.review.requestFailed") : t("message.signFailed")}
                    desc={error}
                  />
                )}
              </Banners>

              {/* Who signs it: the account, as Send's From, picked in its row */}
              <section className="flex flex-col gap-2">
                <h3 className="px-1 text-sm font-medium text-muted-foreground">{t("message.signingAs")}</h3>
                <Rows as="dl">
                  <Property label={t("message.account")}>
                    <span className="-my-1.5 flex min-w-0 justify-end">
                      <AccountSelect noBalance compact />
                    </span>
                  </Property>
                </Rows>
                {watch && <p className="px-1 text-sm text-muted-foreground">{t("message.watchHint")}</p>}
              </section>

              <div className="flex justify-center">
                <button type="submit" className="btn btn-primary btn-lg min-w-64 rounded-full" disabled={!ready}>
                  {busy ? (
                    <Loader2 className="size-4 animate-spin" />
                  ) : watch ? (
                    <QrCode className="size-4" />
                  ) : (
                    <PenLine className="size-4" />
                  )}
                  {watch
                    ? t("message.createRequest")
                    : account.hardware
                      ? t("hardware.send.cta", { device: DEVICE_NAME[account.hardware] })
                      : t("message.signCta")}
                </button>
              </div>
            </form>
          )}
        </motion.div>
      </AnimatePresence>
    </div>
  );
}

/**
 * MessageInput is the message as the card's subject: a label over it, the
 * text, and its size as it is signed, or why it can't be.
 */
function MessageInput({
  value,
  onChange,
  autoFocus,
}: {
  value: string;
  onChange: (v: string) => void;
  autoFocus?: boolean;
}) {
  const t = useT();
  const bytes = messageBytes(value);
  const error =
    bytes > MAX_MESSAGE_BYTES ? t("message.err.tooLong") : hasControl(value) ? t("message.err.control") : null;
  return (
    <div className="flex flex-col gap-2.5">
      <motion.div variants={STAGGER.item} className="flex items-baseline justify-between gap-3">
        <span className="text-sm font-medium text-muted-foreground">{t("message.text")}</span>
        <span
          className={`text-xs tabular-nums ${bytes > MAX_MESSAGE_BYTES ? "text-critical-ink" : "text-muted-foreground"}`}
        >
          {t("message.bytes", { n: bytes, max: MAX_MESSAGE_BYTES })}
        </span>
      </motion.div>
      <motion.textarea
        variants={STAGGER.item}
        aria-label={t("message.text")}
        className="field-sizing-content min-h-36 w-full resize-none bg-transparent text-xl leading-relaxed outline-none placeholder:text-faint"
        rows={5}
        value={value}
        placeholder={t("message.placeholder")}
        onChange={(e) => onChange(e.target.value)}
        spellCheck={false}
        autoFocus={autoFocus}
      />
      {error && (
        <span className="text-sm text-critical-ink" role="alert">
          {error}
        </span>
      )}
    </div>
  );
}

/** The text block a signed message is shared as: what anyone needs to verify it. */
function shareText(s: SignedMessage, t: (k: string) => string): string {
  return `${t("message.share.address")}: ${s.address}\n${t("message.share.message")}:\n${s.message}\n${t("message.share.signature")}: ${s.signature}`;
}

/**
 * Signed is the finish: the message's card, lit as the form's, its tile
 * popping in green and drawing its check, and what to share under it (the
 * address, named where the wallet knows it, the message and the signature,
 * each to copy, or all three together).
 */
function Signed({ signed, onAgain }: { signed: SignedMessage; onAgain: () => void }) {
  const t = useT();
  const { info } = useWallet();
  const accounts = info?.accounts ?? [];
  const own = accounts.find((a) => sameAddress(a.address, signed.address));
  return (
    <div className="flex flex-col gap-5">
      <GlowCard wash>
        <div className="flex flex-col items-center gap-3 py-3 text-center">
          <StatusTile status="paid" arrive className="scale-125" />
          <motion.div
            className="flex flex-col items-center gap-1.5"
            initial={{ opacity: 0, y: 6 }}
            animate={{ opacity: 1, y: 0, transition: { type: "spring", bounce: 0, visualDuration: 0.4, delay: 0.15 } }}
          >
            <h2 className="text-2xl font-semibold tracking-tight">{t("message.signed")}</h2>
            <p className="max-w-md text-muted-foreground">{t("message.signedDesc")}</p>
          </motion.div>
        </div>
      </GlowCard>
      <Rows as="dl" className="w-full text-left">
        <Property label={t("message.share.address")}>
          <AddressAvatar address={signed.address} size={20} />
          {own ? (
            <Tooltip content={signed.address} mono>
              <span className="truncate text-foreground">{accountLabel(own, accounts, t)}</span>
            </Tooltip>
          ) : (
            <span className="selectable truncate font-mono text-sm">{shortHex(signed.address, 8, 6)}</span>
          )}
          <CopyButton value={signed.address} className="-my-1 -mr-2" />
        </Property>
        <div className="flex flex-col gap-1.5 px-5 py-3">
          <dt>{t("message.share.message")}</dt>
          <dd className="selectable break-words whitespace-pre-wrap text-foreground">{signed.message}</dd>
        </div>
        <div className="flex flex-col gap-1.5 px-5 py-3">
          <dt className="flex items-center justify-between">
            {t("message.share.signature")}
            <CopyButton value={signed.signature} className="-my-1 -mr-2" />
          </dt>
          <dd className="selectable font-mono text-xs break-all text-muted-foreground">{signed.signature}</dd>
        </div>
      </Rows>
      <div className="flex justify-center gap-3">
        <CopyAll text={shareText(signed, t)} />
        <button type="button" className="btn btn-flat btn-lg min-w-36 rounded-full px-5" onClick={onAgain}>
          {t("message.another")}
        </button>
      </div>
    </div>
  );
}

/** CopyAll copies what's shared, all three together: saying Copied for a moment. */
function CopyAll({ text }: { text: string }) {
  const t = useT();
  const [copied, setCopied] = useState(false);
  return (
    <button
      type="button"
      className="btn btn-primary btn-lg min-w-44 rounded-full px-5"
      onClick={async () => {
        try {
          await navigator.clipboard.writeText(text);
          setCopied(true);
          window.setTimeout(() => setCopied(false), 1500);
        } catch {
          /* clipboard denied: each part stays selectable */
        }
      }}
    >
      <AnimatePresence mode="popLayout" initial={false}>
        <motion.span
          key={copied ? "done" : "copy"}
          className="flex items-center gap-2"
          initial={{ opacity: 0, y: 6 }}
          animate={{ opacity: 1, y: 0 }}
          exit={{ opacity: 0, y: -6 }}
          transition={{ type: "spring", bounce: 0, visualDuration: 0.25 }}
        >
          {copied ? <Check className="size-4" /> : <Copy className="size-4" />}
          {copied ? t("common.copied") : t("message.copyAll")}
        </motion.span>
      </AnimatePresence>
    </button>
  );
}

/** ScanPanel is a message's scanning step: the shared scanning card, taking signed messages. */
function ScanPanel({
  title,
  desc,
  error,
  onBack,
  onScan,
}: {
  title: string;
  desc: string;
  error: string | null;
  onBack: () => void;
  onScan: (text: string) => void;
}) {
  const t = useT();
  return (
    <ScanCard
      title={title}
      desc={desc}
      error={error}
      accept={(text) => (docKind(text) === "signedMessage" ? null : t("message.scan.notSigned"))}
      onScan={onScan}
      onBack={onBack}
    />
  );
}

/** VerifyMessagePage checks anyone's signed message: it needs no account. */
export function VerifyMessagePage() {
  const t = useT();
  const stagger = useStagger();
  const { info } = useWallet();
  const { byAddress } = useContacts();
  const [address, setAddress] = useState("");
  const [message, setMessage] = useState("");
  const [signature, setSignature] = useState("");
  const [scanning, setScanning] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [check, setCheck] = useState<(MessageCheck & { address: string; message: string }) | null>(null);
  const addressId = useId();
  const signatureId = useId();

  const name = (a: string) => {
    const accounts = info?.accounts ?? [];
    const own = accounts.find((x) => sameAddress(x.address, a));
    if (own) return accountLabel(own, accounts, t);
    return byAddress(a)?.name ?? null;
  };
  const addr = address.trim();
  const ready = isAddress(addr) && messageOk(message) && signature.trim().length > 0 && !busy;

  const verify = async () => {
    if (!ready) return;
    setBusy(true);
    setError(null);
    try {
      const c = await api.messageVerify(addr, message, signature.trim());
      setCheck({ ...c, address: addr, message });
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const step = check ? "result" : scanning ? "scan" : "form";
  const swap = useStepSwap(step);
  return (
    <div className={`flex flex-col gap-6 p-5 ${PAGE_WIDE}`}>
      {/* On the form, the way to fill all three from a code or a file */}
      {step === "form" && (
        <ToolbarAccessory>
          <motion.button
            type="button"
            onClick={() => setScanning(true)}
            whileTap={{ scale: 0.96 }}
            className="no-drag glass flex h-9 items-center gap-1.5 rounded-full px-3.5 font-medium text-foreground/80 transition-colors hover:text-foreground"
          >
            <ScanLine className="size-4" />
            {t("message.verify.scan")}
          </motion.button>
        </ToolbarAccessory>
      )}
      <AnimatePresence mode="wait">
        <motion.div key={step} {...swap} className="flex flex-col gap-5">
          {check ? (
            <VerifyResult
              check={check}
              signerName={name(check.valid ? check.address : check.recovered)}
              claimedName={name(check.address)}
              onBack={() => setCheck(null)}
              onAgain={() => {
                setCheck(null);
                setAddress("");
                setMessage("");
                setSignature("");
              }}
            />
          ) : scanning ? (
            <ScanPanel
              title={t("message.verify.scanTitle")}
              desc={t("message.verify.scanDesc")}
              error={null}
              onBack={() => setScanning(false)}
              onScan={(text) => {
                try {
                  const d = JSON.parse(text) as { address?: string; message?: string; signature?: string };
                  setAddress(d.address ?? "");
                  setMessage(d.message ?? "");
                  setSignature(d.signature ?? "");
                } catch {
                  /* docKind accepted it as JSON */
                }
                setScanning(false);
              }}
            />
          ) : (
            <form
              className="flex flex-col gap-5"
              onSubmit={(e) => {
                e.preventDefault();
                verify();
              }}
            >
              {/* The message, as the page's subject, typed straight onto its card */}
              <GlowCard {...stagger} wash>
                <MessageInput value={message} onChange={setMessage} autoFocus />
              </GlowCard>
              <Banners>
                {error && (
                  <CardRow tone="critical" icon={OctagonAlert} title={t("message.verifyFailed")} desc={error} />
                )}
              </Banners>

              {/* Who is said to have signed it: picked as Send's recipient is, a row once it's an address */}
              <section className="flex flex-col gap-2">
                {/* The field's label (its name to assistive technology) */}
                <label htmlFor={addressId} className="px-1 text-sm font-medium text-muted-foreground">
                  {t("message.verify.signedBy")}
                </label>
                <Panel className="overflow-hidden">
                  <AnimatePresence mode="popLayout" initial={false}>
                    {isAddress(addr) ? (
                      <motion.div key="picked" {...SWAP}>
                        <PickedRecipient
                          address={addr}
                          onChange={() => setAddress("")}
                          hint={t("message.verify.unknown")}
                        />
                      </motion.div>
                    ) : (
                      <motion.div key="field" {...SWAP} className="p-3">
                        <RecipientInput
                          id={addressId}
                          value={address}
                          onChange={setAddress}
                          from=""
                          view={null}
                          autoFocus={false}
                          placeholder="0x…"
                        />
                      </motion.div>
                    )}
                  </AnimatePresence>
                </Panel>
                {addr && !isAddress(addr) && /^0x[0-9a-f]*$/i.test(addr) && (
                  <p className="px-1 text-sm text-critical-ink" role="alert">
                    {t("message.err.address")}
                  </p>
                )}
              </section>

              {/* The signature, whole, wrapping as it's long */}
              <section className="flex flex-col gap-2">
                <label htmlFor={signatureId} className="px-1 text-sm font-medium text-muted-foreground">
                  {t("message.share.signature")}
                </label>
                <Panel className="p-3">
                  <textarea
                    id={signatureId}
                    className="w-full resize-none bg-transparent px-1 font-mono text-sm break-all outline-none placeholder:text-faint"
                    rows={3}
                    value={signature}
                    placeholder="0x…"
                    onChange={(e) => setSignature(e.target.value)}
                    spellCheck={false}
                    autoComplete="off"
                  />
                </Panel>
              </section>

              <div className="flex justify-center">
                <button type="submit" className="btn btn-primary btn-lg min-w-64 rounded-full" disabled={!ready}>
                  {busy ? <Loader2 className="size-4 animate-spin" /> : <FileCheck className="size-4" />}
                  {t("message.verify.cta")}
                </button>
              </div>
            </form>
          )}
        </motion.div>
      </AnimatePresence>
    </div>
  );
}

/**
 * VerifyResult answers on the form's card: its tile popping in, green for a
 * signature by that address, red for one that isn't (the card lit red),
 * then who signed it, as a chip: by name where this wallet knows them, the
 * address beside it; then the message, and Back and Verify another.
 */
function VerifyResult({
  check,
  signerName,
  claimedName,
  onBack,
  onAgain,
}: {
  check: MessageCheck & { address: string; message: string };
  signerName: string | null;
  /** The name of the address it was said to be signed by, where the wallet knows it. */
  claimedName: string | null;
  onBack: () => void;
  onAgain: () => void;
}) {
  const t = useT();
  const who = check.valid ? check.address : check.recovered;
  return (
    <>
      <GlowCard wash={check.valid} tone={check.valid ? null : "critical"} glowAt="center">
        <div className="flex flex-col items-center gap-3 py-3 text-center">
          <StatusTile status={check.valid ? "paid" : "declined"} arrive className="scale-125" />
          <motion.div
            className="flex flex-col items-center gap-1.5"
            initial={{ opacity: 0, y: 6 }}
            animate={{ opacity: 1, y: 0, transition: { type: "spring", bounce: 0, visualDuration: 0.4, delay: 0.15 } }}
          >
            <h2 className="text-2xl font-semibold tracking-tight">
              {check.valid ? t("message.verify.valid") : t("message.verify.invalid")}
            </h2>
            <p className="max-w-md text-muted-foreground">
              {check.valid
                ? t("message.verify.validLead")
                : t("message.verify.invalidLead", { address: claimedName ?? shortHex(check.address, 8, 6) })}
            </p>
          </motion.div>
          {/* Who signed it, as a chip: the name where it's known, the address beside it */}
          <motion.span
            className="mt-1 flex max-w-full items-center gap-2.5 rounded-full bg-muted py-1.5 pr-4 pl-1.5"
            initial={{ opacity: 0, scale: 0.95 }}
            animate={{
              opacity: 1,
              scale: 1,
              transition: { type: "spring", bounce: 0.2, visualDuration: 0.4, delay: 0.25 },
            }}
          >
            <AddressAvatar address={who} size={32} />
            {signerName ? (
              <span className="flex min-w-0 items-baseline gap-2">
                <span className="truncate font-semibold">{signerName}</span>
                <Tooltip content={who} mono>
                  <span className="font-mono text-xs text-muted-foreground">{shortHex(who, 6, 4)}</span>
                </Tooltip>
              </span>
            ) : (
              <GroupedAddress address={who} className="selectable truncate text-sm" />
            )}
          </motion.span>
        </div>
      </GlowCard>
      <Rows as="dl">
        <div className="flex flex-col gap-1.5 px-5 py-3">
          <dt>{t("message.share.message")}</dt>
          <dd className="selectable break-words whitespace-pre-wrap text-foreground">{check.message}</dd>
        </div>
      </Rows>
      <div className="flex justify-center gap-3">
        <button type="button" className="btn btn-flat btn-lg min-w-36 rounded-full px-5" onClick={onBack}>
          <ArrowLeft className="size-4" />
          {t("common.back")}
        </button>
        <button type="button" className="btn btn-primary btn-lg min-w-56 rounded-full px-5" onClick={onAgain}>
          {t("message.verify.another")}
        </button>
      </div>
    </>
  );
}
