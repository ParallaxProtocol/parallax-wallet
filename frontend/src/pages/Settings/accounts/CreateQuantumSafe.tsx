import { useEffect, useState } from "react";
import { AnimatePresence, motion } from "motion/react";
import { Loader2, MessageSquareOff, OctagonAlert, ScrollText, ShieldCheck, TriangleAlert, Wallet } from "lucide-react";
import { api, type PQAccount } from "../../../lib/api";
import { SPRING, useStagger } from "../../../lib/motion";
import { useWallet } from "../../../lib/wallet";
import { useT } from "../../../i18n";
import { Notice } from "../../../components/ui/bits";
import { Panel, Rows } from "../../../components/ui/Panel";
import { CardRow, CardRows } from "../../../components/ui/CardRow";
import { DrawnCheck } from "../../Wallet/common";
import { useBusy, useDefaultName } from "../../Wallet/accountActions";
import { PhraseGrid, PhraseQuiz, PhraseWarning } from "../../Wallet/Phrase";
import { Group } from "../fields";
import { Fact, PassphraseRows } from "./Create";
import { SettingsFlow, Step, StepFooter, ToggleRow } from "./flow";
import { ChoiceRow } from "./common";
import { useFinality } from "../../../lib/finality";

type Stage = "intro" | "phrase" | "confirm" | "passphrase" | "check" | "done";

/**
 * CreateQuantumSafe makes a quantum-safe account (implementation plan
 * §4.3): how it works; a new 24-word phrase written down and four of its
 * words typed back, with no "back up later", or a phrase already in the
 * wallet after the warning that it's only as safe as its weakest copy; an
 * optional passphrase; then the checks against the network, after which
 * the account and its phrase are stored, or nothing is.
 */
export function CreateQuantumSafe({
  lead,
  onBack,
  onDone,
}: {
  lead: string;
  onBack: () => void;
  /** With the account made: its id, for what comes next (its activation). */
  onDone: (id: string) => void;
}) {
  const t = useT();
  const { time } = useFinality();
  const { info, select } = useWallet();
  const defaultName = useDefaultName();
  const stagger = useStagger();
  const [stage, setStage] = useState<Stage>("intro");
  const [source, setSource] = useState<"new" | string>("new");
  const [words, setWords] = useState<string[]>([]);
  const [valid, setValid] = useState(false);
  const [advanced, setAdvanced] = useState(false);
  const [passphrase, setPassphrase] = useState("");
  const [made, setMade] = useState<PQAccount | null>(null);
  const { busy, error, setError, run } = useBusy();

  // The words live here only while the page shows
  useEffect(
    () => () => {
      setWords([]);
      setPassphrase("");
    },
    [],
  );

  const reuse = source !== "new";
  const steps = reuse
    ? [lead, t("pq.create.step.intro"), t("pq.create.step.check"), t("pq.create.step.done")]
    : [
        lead,
        t("pq.create.step.intro"),
        t("wallet.create.step.phrase"),
        t("wallet.create.step.confirm"),
        t("pq.create.step.check"),
        t("pq.create.step.done"),
      ];
  const at = (s: Stage) =>
    reuse
      ? { intro: 1, check: 2, done: 3 }[s as "intro" | "check" | "done"]
      : { intro: 1, phrase: 2, confirm: 3, passphrase: 3, check: 4, done: 5 }[s];

  const create = async () => {
    setStage("check");
    const acc = await run(() =>
      api.pqCreate(
        reuse
          ? { seedId: source, name: defaultName }
          : { words: words.join(" "), passphrase: advanced ? passphrase : "", confirmed: true, name: defaultName },
      ),
    );
    if (acc) {
      setWords([]);
      // The new account is the one shown, as a standard account made here is
      await select(acc.id);
      setMade(acc);
      setStage("done");
    }
  };

  if (stage === "intro") {
    const phrases = info?.seeds ?? [];
    return (
      <SettingsFlow title={t("pq.create.title")} steps={steps} current={at("intro")}>
        <Step>
          <Group title={t("pq.create.step.intro")} desc={t("pq.explain", { time })}>
            <Panel className="px-5 py-6">
              <motion.ol {...stagger} className="flex flex-col gap-6">
                <Fact icon={ScrollText} title={t("pq.create.fact1")} desc={t("pq.create.fact1Desc")} />
                <Fact icon={Wallet} title={t("pq.create.fact2")} desc={t("pq.create.fact2Desc")} />
                <Fact icon={MessageSquareOff} title={t("pq.create.fact3")} desc={t("pq.create.fact3Desc")} />
              </motion.ol>
            </Panel>
          </Group>
          <Group title={t("pq.create.sourceTitle")}>
            <Panel className="overflow-hidden">
              <motion.ul {...stagger} className="divide-y divide-border">
                <ChoiceRow
                  icon={ShieldCheck}
                  title={t("pq.create.newPhrase")}
                  desc={t("pq.create.newPhraseDesc")}
                  badge={source === "new" ? t("pq.create.chosen") : t("wallet.create.recommended")}
                  onClick={() => setSource("new")}
                />
                {phrases.map((p) => (
                  <ChoiceRow
                    key={p.id}
                    icon={ScrollText}
                    title={t("pq.create.reusePhrase", { name: p.name })}
                    desc={t("pq.create.reuseDesc")}
                    badge={source === p.id ? t("pq.create.chosen") : undefined}
                    onClick={() => setSource(p.id)}
                  />
                ))}
              </motion.ul>
            </Panel>
            {reuse && <Notice tone="warn">{t("pq.create.reuseWarn")}</Notice>}
          </Group>
          <Notice tone="info">{t("pq.upgradeOnlyInApp")}</Notice>
          {error && <Notice tone="critical">{error}</Notice>}
          <StepFooter onBack={onBack}>
            <button
              type="button"
              className="btn btn-primary"
              disabled={busy}
              autoFocus
              onClick={async () => {
                if (reuse) return create();
                const w = await run(() => api.pqNewWords());
                if (w) {
                  setWords(w);
                  setStage("phrase");
                }
              }}
            >
              {busy && <Loader2 className="size-3.5 animate-spin" />}
              {t("common.continue")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "phrase") {
    return (
      <SettingsFlow title={t("wallet.phrase.yours")} steps={steps} current={at("phrase")}>
        <Step>
          <Group title={t("wallet.phrase.yours")} desc={t("pq.create.writeDown")}>
            <Panel className="flex flex-col gap-4 p-4">
              <PhraseGrid words={words} />
              <PhraseWarning />
            </Panel>
          </Group>
          <StepFooter onBack={() => setStage("intro")}>
            <button type="button" className="btn btn-primary" onClick={() => setStage("confirm")}>
              {t("wallet.phrase.written")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "confirm" || stage === "passphrase") {
    return (
      <SettingsFlow title={t("wallet.phrase.quizTitle")} steps={steps} current={at(stage)}>
        <Step onSubmit={() => valid && (!advanced || passphrase) && create()}>
          <Group title={t("wallet.phrase.quizTitle")} desc={t("wallet.phrase.quizDesc")}>
            <PhraseQuiz words={words} onValid={setValid} count={4} />
          </Group>
          <Group title={t("wallet.passphrase.label")}>
            <Rows>
              <ToggleRow
                title={t("wallet.passphrase.toggle")}
                desc={t("pq.create.passphraseDesc")}
                checked={advanced}
                onChange={setAdvanced}
              />
              <AnimatePresence initial={false}>
                {advanced && (
                  <motion.div
                    className="overflow-hidden"
                    initial={{ height: 0, opacity: 0 }}
                    animate={{ height: "auto", opacity: 1 }}
                    exit={{ height: 0, opacity: 0 }}
                    transition={SPRING}
                  >
                    <PassphraseRows onChange={setPassphrase} />
                  </motion.div>
                )}
              </AnimatePresence>
            </Rows>
          </Group>
          <StepFooter onBack={() => setStage("phrase")}>
            <button type="submit" className="btn btn-primary" disabled={!valid || (advanced && !passphrase)}>
              {t("pq.create.cta")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "check") {
    return (
      <SettingsFlow title={t("pq.create.step.check")} steps={steps} current={at("check")}>
        <Step>
          <CardRows>
            {busy ? (
              <CardRow tone="info" icon={Loader2} title={t("pq.create.checking")} desc={t("pq.create.checkingDesc")} />
            ) : (
              <CardRow
                tone="critical"
                icon={OctagonAlert}
                title={t("pq.create.failed")}
                desc={error ?? t("pq.create.failedDesc")}
              />
            )}
          </CardRows>
          {!busy && (
            <StepFooter
              onBack={() => {
                setError(null);
                setStage(reuse ? "intro" : "confirm");
              }}
            >
              <button type="button" className="btn btn-primary" onClick={create}>
                {t("pq.create.retry")}
              </button>
            </StepFooter>
          )}
        </Step>
      </SettingsFlow>
    );
  }

  return (
    <SettingsFlow title={t("pq.create.step.done")} steps={steps} current={at("done")}>
      <Step>
        <div className="flex flex-col items-center gap-4 py-6 text-center">
          <span className="scale-125">
            <DrawnCheck />
          </span>
          <h2 className="text-xl font-semibold">{t("pq.create.ready", { name: made?.name || t("pq.badge") })}</h2>
          <p className="max-w-md text-muted-foreground">{t("pq.create.readyDesc", { time })}</p>
          <p className="flex max-w-md items-start gap-2 text-left text-sm text-warn-ink">
            <TriangleAlert className="mt-px size-4 shrink-0" />
            {t("pq.create.oneComputer")}
          </p>
        </div>
        <StepFooter>
          <button type="button" className="btn btn-primary" onClick={() => made && onDone(made.id)} autoFocus>
            {t("pq.create.toActivate")}
          </button>
        </StepFooter>
      </Step>
    </SettingsFlow>
  );
}
