import { useEffect, useState } from "react";
import { motion } from "motion/react";
import { Clock, Loader2, Wallet } from "lucide-react";
import { api, walletError, type PQActivationQuote, type WalletAccount } from "../../../lib/api";
import { formatUnits, parseUnits } from "../../../lib/format";
import { useNode } from "../../../lib/live";
import { useStagger } from "../../../lib/motion";
import { accountLabel, useBalances, useWallet } from "../../../lib/wallet";
import { useT } from "../../../i18n";
import { Notice } from "../../../components/ui/bits";
import { Panel, Property, Rows } from "../../../components/ui/Panel";
import { RadioMark } from "../../../components/ui/Choice";
import { StepMark } from "../../../components/ui/StepMark";
import { AddressAvatar } from "../../../components/ui/AddressAvatar";
import { Balance, QuantumSafeBadge } from "../../../components/ui/AccountParts";
import { Group } from "../fields";
import { Fact } from "./Create";
import { FieldRow, SettingsFlow, Step, StepFooter } from "./flow";
import { useFinality } from "../../../lib/finality";

const LAX_DECIMALS = 18;
const lax = (wei: string) => formatUnits(wei, LAX_DECIMALS);

type Stage = "intro" | "pay" | "review" | "activating";

/** canPay reports whether an account can pay an activation: a standard one whose key is here. */
const canPay = (a: WalletAccount) => a.kind === "standard" && !a.watchOnly && !a.retiredInto;

/**
 * ActivateQuantumSafe activates a quantum-safe account with a payment
 * from one of the wallet's standard accounts (PQ-ACCOUNT-SPEC.md §9.2): how
 * it works; which account pays, and how much moves into it; a review of the
 * amount, the network fee, the fee reserve and the total; then the
 * activation on its way to final, after which the account can send and
 * receive. Until then the app shows its Send and Receive greyed out.
 */
export function ActivateQuantumSafe({
  account,
  lead,
  onBack,
  onDone,
}: {
  account: WalletAccount;
  lead: string;
  onBack: () => void;
  onDone: () => void;
}) {
  const t = useT();
  const { time } = useFinality();
  const stagger = useStagger();
  const { info, refresh } = useWallet();
  const balances = useBalances();
  const head = useNode()?.currentBlock ?? 0;
  const [stage, setStage] = useState<Stage>("intro");
  const payers = (info?.accounts ?? []).filter(canPay);
  const [from, setFrom] = useState(payers[0]?.id ?? "");
  const [amount, setAmount] = useState("");
  const [quote, setQuote] = useState<PQActivationQuote | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const payer = payers.find((a) => a.id === from) ?? null;
  const name = info ? accountLabel(account, info.accounts, t) : account.name;
  const valueWei = parseUnits(amount, LAX_DECIMALS);
  const [min, setMin] = useState("10000000000000000"); // 0.01 LAX, until the backend says

  // It starts at what it needs
  useEffect(() => {
    api.pqActivationNeeded(account.id).then(
      (need) => setAmount((a) => a || formatUnits(need, LAX_DECIMALS)),
      () => {},
    );
  }, [account.id]);

  // Activating: the account's state again with each block, until it's final
  useEffect(() => {
    if (stage === "activating") refresh();
  }, [stage, head, refresh]);

  const steps = [
    lead,
    t("pq.create.step.intro"),
    t("pq.activate.step.pay"),
    t("wallet.send.review"),
    t("pq.state.deploying"),
  ];
  const at = { intro: 1, pay: 2, review: 3, activating: 4 }[stage];

  const run = async (f: () => Promise<void>) => {
    setBusy(true);
    setError(null);
    try {
      await f();
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const max = () =>
    run(async () => {
      if (!payer) return;
      const q = await api.pqActivationQuote(account.id, payer.address, "1");
      setMin(q.minValueWei);
      setAmount(lax(q.maxValueWei));
    });

  const review = () =>
    run(async () => {
      if (!payer || valueWei === null) return;
      const q = await api.pqActivationQuote(account.id, payer.address, valueWei.toString());
      setMin(q.minValueWei);
      setQuote(q);
      setStage("review");
    });

  const activate = () =>
    run(async () => {
      if (!payer || !quote) return;
      await api.pqActivateFrom(account.id, payer.address, quote.valueWei);
      await refresh();
      setStage("activating");
    });

  if (stage === "intro") {
    return (
      <SettingsFlow title={t("pq.activate.title")} steps={steps} current={at}>
        <Step>
          <Group title={t("pq.create.step.intro")} desc={t("pq.explain", { time })}>
            <Panel className="px-5 py-6">
              <motion.ol {...stagger} className="flex flex-col gap-6">
                <Fact icon={Wallet} title={t("pq.activate.fact1")} desc={t("pq.activate.fact1Desc")} />
                <Fact icon={Clock} title={t("pq.activate.fact2")} desc={t("pq.activate.fact2Desc", { time })} />
              </motion.ol>
            </Panel>
          </Group>
          <StepFooter onBack={onBack}>
            <button type="button" className="btn btn-primary" autoFocus onClick={() => setStage("pay")}>
              {t("common.continue")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "pay") {
    return (
      <SettingsFlow title={t("pq.activate.step.pay")} steps={steps} current={at}>
        <Step onSubmit={() => !busy && payer && valueWei !== null && valueWei > 0n && review()}>
          <Group title={t("pq.activate.step.pay")} desc={t("pq.activate.payDesc")}>
            {payers.length === 0 ? (
              <Notice tone="info">{t("pq.activate.none")}</Notice>
            ) : (
              <Panel className="flex flex-col divide-y divide-border overflow-hidden">
                {payers.map((a) => (
                  <button
                    key={a.id}
                    type="button"
                    onClick={() => setFrom(a.id)}
                    aria-pressed={a.id === from}
                    className={`flex items-center gap-3.5 px-4 py-3 text-left transition-colors ${
                      a.id === from ? "bg-selected/60" : "hover:bg-hover"
                    }`}
                  >
                    <RadioMark selected={a.id === from} />
                    <AddressAvatar address={a.address} size={32} />
                    <span className="min-w-0 flex-1 truncate">{info ? accountLabel(a, info.accounts, t) : a.name}</span>
                    <span className="shrink-0 tabular-nums">
                      <Balance wei={balances[a.id]} />
                    </span>
                  </button>
                ))}
              </Panel>
            )}
          </Group>
          {payers.length > 0 && (
            <Group title={t("wallet.send.amount")}>
              <Rows>
                <FieldRow label={t("wallet.send.amount")} desc={t("pq.activate.amountHint", { min: lax(min) })}>
                  {(id) => (
                    <span className="flex items-center gap-2">
                      <input
                        id={id}
                        className="input min-w-0 flex-1 tabular-nums"
                        inputMode="decimal"
                        value={amount}
                        onChange={(e) => setAmount(e.target.value.replace(",", "."))}
                        autoComplete="off"
                      />
                      <span className="text-muted-foreground">LAX</span>
                      <button type="button" className="btn btn-flat btn-sm" onClick={max} disabled={busy || !payer}>
                        {t("wallet.send.max")}
                      </button>
                    </span>
                  )}
                </FieldRow>
              </Rows>
            </Group>
          )}
          {error && <Notice tone="critical">{error}</Notice>}
          <StepFooter onBack={() => setStage("intro")}>
            <button
              type="submit"
              className="btn btn-primary"
              disabled={busy || !payer || valueWei === null || valueWei <= 0n}
            >
              {busy && <Loader2 className="size-3.5 animate-spin" />}
              {t("wallet.send.review")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "review" && quote && payer) {
    return (
      <SettingsFlow title={t("wallet.send.review")} steps={steps} current={at}>
        <Step onSubmit={() => !busy && quote.sufficient && activate()}>
          <Group title={t("wallet.send.review")}>
            <Rows as="dl">
              <Property label={t("wallet.send.from")}>
                <AddressAvatar address={payer.address} size={20} />
                <span className="truncate">{info ? accountLabel(payer, info.accounts, t) : payer.name}</span>
              </Property>
              <Property label={t("wallet.send.to")}>
                <AddressAvatar address={account.address} size={20} />
                <span className="truncate">{name}</span>
                <QuantumSafeBadge />
              </Property>
              <Property label={t("wallet.send.amount")}>{lax(quote.valueWei)} LAX</Property>
              <Property label={t("wallet.review.fee")}>{lax(quote.feeWei)} LAX</Property>
              {quote.reserveWei !== "0" && (
                <Property label={t("pq.review.reserve")}>
                  {t("pq.review.reserveValue", { amount: lax(quote.reserveWei) })}
                </Property>
              )}
              <Property label={t("wallet.review.total")}>
                <span className="font-semibold text-foreground">{lax(quote.totalWei)} LAX</span>
              </Property>
            </Rows>
          </Group>
          {!quote.sufficient && <Notice tone="critical">{t("wallet.err.insufficient")}</Notice>}
          {error && <Notice tone="critical">{error}</Notice>}
          <StepFooter onBack={() => setStage("pay")}>
            <button type="submit" className="btn btn-primary" disabled={busy || !quote.sufficient} autoFocus>
              {busy && <Loader2 className="size-3.5 animate-spin" />}
              {busy ? t("wallet.review.signing") : t("pq.activate.cta")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  // On its way: paid, activating until it's final, then done
  const live = info?.accounts.find((a) => a.id === account.id);
  const done = live?.pq?.state === "deployed";
  const marks = [t("pq.activate.step.paid"), t("pq.state.deploying"), t("pq.move.step.done")];
  const current = done ? 3 : 1;
  return (
    <SettingsFlow title={t("pq.state.deploying")} steps={steps} current={at}>
      <Step>
        <Panel className="flex flex-col gap-4 p-5">
          <ol aria-label={t("pq.move.progress")} className="flex flex-col gap-2.5">
            {marks.map((label, i) => (
              <li
                key={i}
                className={`flex items-center gap-2.5 ${i > current ? "text-muted-foreground" : ""}`}
                aria-current={i === current ? "step" : undefined}
              >
                <StepMark state={i < current || done ? "done" : i === current ? "current" : "todo"} size={18} />
                {label}
              </li>
            ))}
          </ol>
          <p className="text-sm text-muted-foreground">{t("pq.receive.activating", { time })}</p>
        </Panel>
        <StepFooter>
          <button type="button" className="btn btn-primary" onClick={onDone} autoFocus>
            {t("common.done")}
          </button>
        </StepFooter>
      </Step>
    </SettingsFlow>
  );
}
