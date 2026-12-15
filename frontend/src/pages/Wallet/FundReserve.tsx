import { useEffect, useState, type ReactNode } from "react";
import { Fuel, Loader2 } from "lucide-react";
import { api, BackendError, walletError, type PQFundReserveQuote, type WalletAccount } from "../../lib/api";
import { formatLax, sameAddress, shortHex } from "../../lib/format";
import { accountLabel, useBalances, useWallet } from "../../lib/wallet";
import { useT } from "../../i18n";
import { Notice } from "../../components/ui/bits";
import { Modal, ModalForm } from "../../components/ui/Modal";
import { RadioMark } from "../../components/ui/Choice";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { Balance } from "../../components/ui/AccountParts";
import { canPay } from "./accountActions";

/**
 * Codes after which funding has nothing left to try: the reserve holds
 * enough or a transfer to it is on its way, or it's set aside. Said with
 * only Close, which reads the account again.
 */
const SETTLED = new Set(["pq.err.reserveFull", "pq.err.reserveDrained"]);

/**
 * FundReserveModal funds a quantum-safe account's fee reserve from one of
 * the wallet's standard accounts (docs/virtual-sphincsplus-spec.md §16.4): a plain
 * transfer to the reserve's address, topping it up to what one payment
 * takes at most. For an account whose reserve wasn't funded with its
 * activation, or ran low, which with no relay service set up can't send.
 * Priced as it opens, and again for another paying account; the transfer
 * is bound to the total shown, and priced again beside the error when the
 * fee went up since. Back is first, as the Replace dialog's. Refused as
 * there's nothing to fund (SETTLED), it says why with only Close.
 */
export function FundReserveModal({
  id,
  open,
  onClose,
  onDone,
}: {
  /** The quantum-safe account whose reserve it funds, by its ID. */
  id: string;
  open: boolean;
  onClose: () => void;
  onDone: () => void;
}) {
  const t = useT();
  const { info } = useWallet();
  const balances = useBalances();
  const payers = (info?.accounts ?? []).filter(canPay);
  // The one holding the most, at first: the likeliest to pay it
  const richest = [...payers].sort((a, b) => {
    const [x, y] = [BigInt(balances[a.id] || "0"), BigInt(balances[b.id] || "0")];
    return x === y ? 0 : x > y ? -1 : 1;
  })[0];
  const [from, setFrom] = useState<string | null>(null);
  const payer = payers.find((a) => a.id === from) ?? null;
  const [quote, setQuote] = useState<PQFundReserveQuote | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [tries, setTries] = useState(0);
  // Nothing left to try here (SETTLED): why, and Close
  const [settled, setSettled] = useState<string | null>(null);
  // Priced once since it opened: another payer's price is read in place, not behind the spinner
  const [priced, setPriced] = useState(false);

  // Opened afresh each time: the account that pays chosen again
  useEffect(() => {
    if (!open) return;
    setFrom(null);
    setPriced(false);
    setSettled(null);
  }, [open]);
  const richestId = richest?.id;
  useEffect(() => {
    if (open && from === null && richestId) setFrom(richestId);
  }, [open, from, richestId]);
  // Priced for the account that pays, as it opens and when another is picked
  const payerAddress = payer?.address;
  useEffect(() => {
    setQuote(null);
    setError(null);
    if (!open || !payerAddress) return;
    let alive = true;
    api
      .pqFundReserveQuote(id, payerAddress)
      .then((q) => {
        if (!alive) return;
        setQuote(q);
        setPriced(true);
      })
      .catch((e: unknown) => {
        if (!alive) return;
        if (e instanceof BackendError && SETTLED.has(e.code ?? "")) setSettled(walletError(e, t));
        else setError(walletError(e, t));
      });
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, id, payerAddress, tries]);

  const label = (a: WalletAccount) => (info ? accountLabel(a, info.accounts, t) : a.name);
  const ready = !!quote && quote.sufficient && !!payer && sameAddress(quote.from, payer.address);

  const go = async () => {
    if (!quote || !ready || busy) return;
    setBusy(true);
    setError(null);
    try {
      await api.pqFundReserve(id, quote.from, quote.totalWei);
      onDone();
    } catch (e) {
      if (e instanceof BackendError && SETTLED.has(e.code ?? "")) {
        setSettled(walletError(e, t));
        return;
      }
      setError(walletError(e, t));
      // Dearer than shown: the new price beside the error, to fund at it
      if (e instanceof BackendError && e.code === "pq.err.priceChanged") {
        await api.pqFundReserveQuote(id, quote.from).then(setQuote, () => {});
      }
    } finally {
      setBusy(false);
    }
  };

  return (
    <Modal open={open} onClose={onClose} title={t("pq.fund.title")} icon={<Fuel className="size-4" />}>
      <ModalForm
        // Priced first, then sent: the dialog holds a spinner through both
        busy={busy || (!priced && !quote && !error && !settled && payers.length > 0)}
        onSubmit={settled ? onDone : go}
        footer={
          settled ? (
            <button type="submit" className="btn btn-primary" autoFocus>
              {t("common.close")}
            </button>
          ) : (
            <>
              <button type="button" className="btn btn-secondary" onClick={onClose}>
                {t("common.back")}
              </button>
              {/* Its price couldn't be read: reading it again is what's left to do */}
              {!quote && error && payer ? (
                <button type="button" className="btn btn-primary" onClick={() => setTries((n) => n + 1)} autoFocus>
                  {t("pq.create.retry")}
                </button>
              ) : (
                <button type="submit" className="btn btn-primary" disabled={busy || !ready} autoFocus>
                  {busy && <Loader2 className="size-3.5 animate-spin" />}
                  {busy ? t("wallet.review.signing") : t("pq.fund.cta")}
                </button>
              )}
            </>
          )
        }
      >
        <p className="text-muted-foreground">{t("pq.fund.desc")}</p>
        {settled && <Notice tone="info">{settled}</Notice>}
        {!settled && payers.length === 0 && <Notice tone="info">{t("pq.fund.noPayer")}</Notice>}
        {/* Which account pays, when there's a choice */}
        {!settled && payers.length > 1 && (
          <div className="flex flex-col divide-y divide-border overflow-hidden rounded-xl border border-border">
            {payers.map((a) => (
              <button
                key={a.id}
                type="button"
                onClick={() => setFrom(a.id)}
                aria-pressed={a.id === payer?.id}
                disabled={busy}
                className={`flex items-center gap-3.5 px-4 py-3 text-left transition-colors ${
                  a.id === payer?.id ? "bg-selected/60" : "hover:bg-hover"
                }`}
              >
                <RadioMark selected={a.id === payer?.id} />
                <AddressAvatar address={a.address} size={28} />
                <span className="min-w-0 flex-1 truncate">{label(a)}</span>
                <span className="shrink-0 text-sm text-muted-foreground tabular-nums">
                  <Balance wei={balances[a.id]} />
                </span>
              </button>
            ))}
          </div>
        )}
        {!quote && !error && !settled && priced && (
          <span className="flex items-center gap-2 text-sm text-muted-foreground">
            <Loader2 className="size-3.5 animate-spin" />
            {t("pq.quote.loading")}
          </span>
        )}
        {quote && payer && !settled && (
          <>
            <dl className="space-y-2 rounded-xl bg-muted px-4 py-3 text-sm tabular-nums">
              {payers.length === 1 && <Row label={t("wallet.send.from")}>{label(payer)}</Row>}
              <Row label={t("pq.fund.to")}>
                <span className="font-mono">{shortHex(quote.gasKey, 6, 4)}</span>
              </Row>
              <Row label={t("pq.fund.holds")}>{formatLax(quote.reserveWei, 8)} LAX</Row>
              <Row label={t("mempool.value")}>{formatLax(quote.valueWei, 8)} LAX</Row>
              <Row label={t("wallet.review.fee")}>{formatLax(quote.feeWei, 8)} LAX</Row>
              <Row label={t("wallet.review.total")}>
                <span className="font-semibold text-foreground">{formatLax(quote.totalWei, 8)} LAX</span>
              </Row>
            </dl>
            {!quote.sufficient && <Notice tone="critical">{t("wallet.err.insufficient")}</Notice>}
          </>
        )}
        {error && <Notice tone="critical">{error}</Notice>}
      </ModalForm>
    </Modal>
  );
}

function Row({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="flex items-baseline justify-between gap-3">
      <dt className="text-muted-foreground">{label}</dt>
      <dd className="text-right">{children}</dd>
    </div>
  );
}
