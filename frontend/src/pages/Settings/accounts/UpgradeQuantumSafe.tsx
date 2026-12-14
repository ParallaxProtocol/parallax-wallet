import { useEffect, useState } from "react";
import { motion } from "motion/react";
import { Loader2, ShieldCheck, ShieldPlus, Wallet } from "lucide-react";
import { api, walletError, type PQAccount, type PQMove, type PQMovePlan } from "../../../lib/api";
import { formatBalance, formatInt, formatLax, sameAddress, shortHex } from "../../../lib/format";
import { useStagger } from "../../../lib/motion";
import { accountLabel, useWallet } from "../../../lib/wallet";
import { useT } from "../../../i18n";
import { Notice } from "../../../components/ui/bits";
import { Panel } from "../../../components/ui/Panel";
import { Pill } from "../../../components/ui/Pill";
import { AddressAvatar } from "../../../components/ui/AddressAvatar";
import { Checkbox } from "../../Wallet/common";
import { MoveProgress, useMove } from "../../Wallet/Move";
import { Group } from "../fields";
import { Fact } from "./Create";
import { CreateQuantumSafe } from "./CreateQuantumSafe";
import { SettingsFlow, Step, StepFooter } from "./flow";
import { ChoiceRow } from "./common";
import { useFinality } from "../../../lib/finality";

type Stage = "intro" | "target" | "create" | "sources" | "behind" | "review" | "progress";

/**
 * UpgradeQuantumSafe moves plain accounts' LAX into a quantum-safe account
 * (implementation plan §4.4, PQ-ACCOUNT-SPEC.md §10.1): into one made now
 * or one the wallet has, from the accounts picked (exposed ones first),
 * after saying what stays behind and what it costs. The move is the
 * backend's, resumed after a restart; the old accounts are retired once
 * it's final.
 */
export function UpgradeQuantumSafe({
  lead,
  onBack,
  onDone,
}: {
  lead: string;
  onBack: () => void;
  /** With the account the funds move into, to show it. */
  onDone: (into: string) => void;
}) {
  const t = useT();
  const { time } = useFinality();
  const { info, refresh } = useWallet();
  const stagger = useStagger();
  const running = useMove();
  const [stage, setStage] = useState<Stage>("intro");
  const [targets, setTargets] = useState<PQAccount[]>([]);
  const [target, setTarget] = useState<PQAccount | null>(null);
  const [plan, setPlan] = useState<PQMovePlan | null>(null);
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [understood, setUnderstood] = useState(false);
  const [move, setMove] = useState<PQMove | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    api.pqAccounts().then(
      (l) => setTargets(l.filter((a) => a.state !== "watch")),
      () => {},
    );
  }, []);

  const steps = [
    lead,
    t("pq.upgrade.step.intro"),
    t("pq.upgrade.step.into"),
    t("pq.upgrade.step.choose"),
    t("pq.upgrade.step.behind"),
    t("pq.upgrade.step.review"),
    t("pq.upgrade.step.progress"),
  ];
  const at = { intro: 1, target: 2, create: 2, sources: 3, behind: 4, review: 5, progress: 6 }[stage];
  const name = (address: string) => {
    const a = info?.accounts.find((x) => sameAddress(x.address, address));
    return a ? accountLabel(a, info!.accounts, t) : shortHex(address, 8, 6);
  };

  const loadPlan = async (into: PQAccount) => {
    setTarget(into);
    setBusy(true);
    setError(null);
    try {
      const p = await api.pqMovePlan(into.id);
      setPlan(p);
      setPicked(new Set(p.sources.filter((s) => s.movable && BigInt(s.balanceWei) > 0n).map((s) => s.address)));
      setStage("sources");
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  // A move already running: its progress, nothing else
  if (running && running.stage !== "done" && stage !== "progress") {
    return (
      <SettingsFlow title={t("pq.upgrade.title")} steps={steps} current={6}>
        <Step>
          <MoveProgress move={running} />
          <StepFooter onBack={onBack}>
            <button type="button" className="btn btn-primary" onClick={() => onDone(running.into)}>
              {t("common.done")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "intro") {
    return (
      <SettingsFlow title={t("pq.upgrade.title")} steps={steps} current={at}>
        <Step>
          <Group title={t("pq.upgrade.step.intro")} desc={t("pq.explain", { time })}>
            <Panel className="px-5 py-6">
              <motion.ol {...stagger} className="flex flex-col gap-6">
                <Fact icon={ShieldPlus} title={t("pq.upgrade.fact1")} desc={t("pq.upgrade.fact1Desc", { time })} />
                <Fact icon={Wallet} title={t("pq.upgrade.fact2")} desc={t("pq.upgrade.fact2Desc")} />
              </motion.ol>
            </Panel>
          </Group>
          <Notice tone="info">{t("pq.upgradeOnlyInApp")}</Notice>
          <StepFooter onBack={onBack}>
            <button
              type="button"
              className="btn btn-primary"
              autoFocus
              onClick={() => setStage(targets.length > 0 ? "target" : "create")}
            >
              {t("common.continue")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "create") {
    return (
      <CreateQuantumSafe
        lead={lead}
        onBack={() => setStage(targets.length > 0 ? "target" : "intro")}
        // The move activates it: on to what to move into it
        onDone={async (id) => {
          const list = await api.pqAccounts().catch(() => []);
          const made = list.find((a) => a.id === id);
          if (made) loadPlan(made);
        }}
      />
    );
  }

  if (stage === "target") {
    return (
      <SettingsFlow title={t("pq.upgrade.step.into")} steps={steps} current={at}>
        <Step>
          <Group title={t("pq.upgrade.intoTitle")}>
            <Panel className="overflow-hidden">
              <motion.ul {...stagger} className="divide-y divide-border">
                {targets.map((a) => (
                  <ChoiceRow
                    key={a.id}
                    icon={ShieldCheck}
                    title={a.name || t("pq.restore.accountN", { n: formatInt(a.index + 1) })}
                    desc={a.state === "deployed" ? t("pq.badge") : t(`pq.state.${a.state}`)}
                    onClick={() => loadPlan(a)}
                  />
                ))}
                <ChoiceRow
                  icon={ShieldPlus}
                  title={t("pq.upgrade.intoNew")}
                  desc={t("pq.create.newPhraseDesc")}
                  onClick={() => setStage("create")}
                />
              </motion.ul>
            </Panel>
          </Group>
          {busy && <Loader2 className="size-4 animate-spin text-muted-foreground" />}
          {error && <Notice tone="critical">{error}</Notice>}
          <StepFooter onBack={() => setStage("intro")}>{null}</StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  const chosen = plan?.sources.filter((s) => picked.has(s.address)) ?? [];
  const total = chosen.reduce((s, x) => s + BigInt(x.balanceWei), 0n);

  if (stage === "sources" && plan) {
    return (
      <SettingsFlow title={t("pq.upgrade.step.choose")} steps={steps} current={at}>
        <Step>
          <Group title={t("pq.upgrade.chooseTitle")} desc={t("pq.upgrade.chooseDesc")}>
            <Panel className="flex flex-col divide-y divide-border">
              {plan.sources.map((s) => {
                const empty = BigInt(s.balanceWei) === 0n;
                const can = s.movable && !empty;
                return (
                  <label
                    key={s.address}
                    className={`flex items-center gap-3.5 px-4 py-3 ${can ? "cursor-pointer hover:bg-hover" : "opacity-60"}`}
                  >
                    <input
                      type="checkbox"
                      className="size-4 shrink-0 accent-[var(--brand-fill)]"
                      checked={picked.has(s.address)}
                      disabled={!can}
                      onChange={() =>
                        setPicked((p) => {
                          const next = new Set(p);
                          if (next.has(s.address)) next.delete(s.address);
                          else next.add(s.address);
                          return next;
                        })
                      }
                    />
                    <AddressAvatar address={s.address} size={32} />
                    <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="flex items-center gap-2 truncate font-medium">
                        {name(s.address)}
                        {s.exposed && !empty && <Pill tone="warn">{t("pq.upgrade.moveFirst")}</Pill>}
                      </span>
                      {!s.movable && (
                        <span className="text-sm text-muted-foreground">{t("pq.upgrade.notMovable")}</span>
                      )}
                      {s.tokens.length > 0 && (
                        <span className="truncate text-sm text-muted-foreground">
                          {t("pq.upgrade.tokensStay", {
                            tokens: s.tokens.map((x) => x.symbol || shortHex(x.token, 6, 4)).join(", "),
                          })}
                        </span>
                      )}
                    </span>
                    <span className="shrink-0 tabular-nums">{formatBalance(s.balanceWei)} LAX</span>
                  </label>
                );
              })}
            </Panel>
          </Group>
          {error && <Notice tone="critical">{error}</Notice>}
          <StepFooter onBack={() => setStage(targets.length > 0 ? "target" : "intro")}>
            <button
              type="button"
              className="btn btn-primary"
              disabled={chosen.length === 0}
              onClick={() => setStage("behind")}
            >
              {t("common.continue")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "behind" && plan) {
    const found = chosen.flatMap((s) => s.staysBehind.map((b) => ({ ...b, from: s.address })));
    return (
      <SettingsFlow title={t("pq.upgrade.step.behind")} steps={steps} current={at}>
        <Step>
          <Group title={t("pq.upgrade.behindTitle")} desc={t("pq.upgrade.behindDesc")}>
            <Panel className="flex flex-col divide-y divide-border">
              {found.map((b, i) => (
                <div key={i} className="flex flex-col gap-0.5 px-4 py-3">
                  <span className="font-medium">{t(`pq.upgrade.behind.${b.kind}`)}</span>
                  <span className="text-sm text-muted-foreground">
                    {t("pq.upgrade.behindOf", { account: name(b.from), contract: shortHex(b.contract, 8, 6) })}
                  </span>
                </div>
              ))}
              {chosen.some((s) => s.tokens.length > 0) && (
                <div className="px-4 py-3 text-sm">
                  {chosen
                    .filter((s) => s.tokens.length > 0)
                    .map((s) =>
                      t("pq.upgrade.tokensStay", {
                        tokens: s.tokens.map((x) => x.symbol || shortHex(x.token, 6, 4)).join(", "),
                      }),
                    )
                    .join(" ")}
                </div>
              )}
              <div className="px-4 py-3 text-sm">{t("pq.upgrade.behindPool")}</div>
              <div className="px-4 py-3 text-sm">{t("pq.upgrade.behindExchange")}</div>
            </Panel>
          </Group>
          <Checkbox checked={understood} onChange={setUnderstood}>
            {t("pq.upgrade.understand")}
          </Checkbox>
          <StepFooter onBack={() => setStage("sources")}>
            <button type="button" className="btn btn-primary" disabled={!understood} onClick={() => setStage("review")}>
              {t("common.continue")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "review" && plan && target) {
    return (
      <SettingsFlow title={t("pq.upgrade.step.review")} steps={steps} current={at}>
        <Step>
          <Panel className="flex flex-col gap-2 p-5">
            <span className="text-lg font-semibold tabular-nums">
              {t("pq.upgrade.review", { amount: formatLax(total.toString(), 6), n: formatInt(chosen.length) })}
            </span>
            <span className="text-muted-foreground tabular-nums">
              {t("pq.upgrade.reviewFee", { fee: formatLax(plan.feeWei, 6), max: formatLax(plan.feeMaxWei, 6) })}
            </span>
            <span className="text-muted-foreground">{t("pq.upgrade.reviewTime", { time })}</span>
          </Panel>
          {error && <Notice tone="critical">{error}</Notice>}
          <StepFooter onBack={() => setStage("behind")}>
            <button
              type="button"
              className="btn btn-primary"
              disabled={busy}
              onClick={async () => {
                setBusy(true);
                setError(null);
                try {
                  setMove(
                    await api.pqMove(
                      target.id,
                      chosen.map((s) => s.address),
                    ),
                  );
                  await refresh();
                  setStage("progress");
                } catch (e) {
                  setError(walletError(e, t));
                } finally {
                  setBusy(false);
                }
              }}
            >
              {busy && <Loader2 className="size-3.5 animate-spin" />}
              {t("pq.upgrade.cta")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  const shown = running ?? move;
  return (
    <SettingsFlow title={t("pq.upgrade.step.progress")} steps={steps} current={6}>
      <Step>
        {shown && <MoveProgress move={shown} />}
        <StepFooter>
          <button type="button" className="btn btn-primary" onClick={() => onDone(shown?.into ?? "")} autoFocus>
            {t("common.done")}
          </button>
        </StepFooter>
      </Step>
    </SettingsFlow>
  );
}
