import { useEffect, useState } from "react";
import { AnimatePresence, motion } from "motion/react";
import {
  Loader2,
  MessageSquareOff,
  OctagonAlert,
  RefreshCw,
  ScrollText,
  ShieldCheck,
  TriangleAlert,
  Wallet,
} from "lucide-react";
import { api, onEvent, type PQAccount, type PQCreateProgress } from "../../../lib/api";
import { formatPercent } from "../../../lib/format";
import { nodeState, syncProgress, useNode } from "../../../lib/live";
import { SPRING, useStagger } from "../../../lib/motion";
import { useWallet } from "../../../lib/wallet";
import { useT } from "../../../i18n";
import { Meter, Notice } from "../../../components/ui/bits";
import { Panel, Rows } from "../../../components/ui/Panel";
import { CardRow, CardRows } from "../../../components/ui/CardRow";
import { DrawnCheck, NodeOffRow } from "../../Wallet/common";
import { useBusy, useDefaultName } from "../../Wallet/accountActions";
import { PhraseGrid, PhraseQuiz, PhraseWarning } from "../../Wallet/Phrase";
import { Group } from "../fields";
import { Fact, PassphraseRows } from "./Create";
import { SettingsFlow, Step, StepFooter, ToggleRow } from "./flow";
import { useFinality } from "../../../lib/finality";

type Stage = "intro" | "phrase" | "confirm" | "passphrase" | "check" | "done";

/** pqSteps are the steps making a quantum-safe account goes through, after `lead`, the step before them. */
export const pqSteps = (t: (k: string) => string, lead: string) => [
  lead,
  t("pq.create.step.intro"),
  t("wallet.create.step.phrase"),
  t("wallet.create.step.confirm"),
  t("pq.create.step.check"),
  t("pq.create.step.done"),
];

/**
 * CreateQuantumSafe makes a quantum-safe account (implementation plan
 * §4.3): how it works; a new 24-word phrase written down and four of its
 * words typed back, with no "back up later", and an optional passphrase;
 * then the checks against the network, after which the account and its
 * phrase are stored, or nothing is. The checks need the node synced, so
 * the phrase isn't made until it is: a phrase written down for an account
 * that then can't be made belongs to nothing. One from a phrase already
 * in the wallet is made in place, in that phrase's group
 * (lib/accountCreating.ts).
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
  const { select } = useWallet();
  const defaultName = useDefaultName();
  const stagger = useStagger();
  const [stage, setStage] = useState<Stage>("intro");
  const [words, setWords] = useState<string[]>([]);
  const [valid, setValid] = useState(false);
  const [advanced, setAdvanced] = useState(false);
  const [passphrase, setPassphrase] = useState("");
  const [made, setMade] = useState<PQAccount | null>(null);
  // How far the checks have come, as the backend tells it
  const [progress, setProgress] = useState<PQCreateProgress | null>(null);
  useEffect(() => onEvent<PQCreateProgress>("pq-create", setProgress), []);
  const { busy, error, setError, run } = useBusy();
  const node = useNode();
  const nodeNow = nodeState(node);

  // The words live here only while the page shows
  useEffect(
    () => () => {
      setWords([]);
      setPassphrase("");
    },
    [],
  );

  const steps = pqSteps(t, lead);
  const at = (s: Stage) => ({ intro: 1, phrase: 2, confirm: 3, passphrase: 3, check: 4, done: 5 })[s];

  const create = async () => {
    setProgress(null);
    setStage("check");
    const acc = await run(() =>
      api.pqCreate({
        words: words.join(" "),
        passphrase: advanced ? passphrase : "",
        confirmed: true,
        name: defaultName,
      }),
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
          <Notice tone="info">{t("pq.upgradeOnlyInApp")}</Notice>
          {/* Its checks go through the node: no phrase is made until they can run */}
          {nodeNow === "stopped" && (
            <Panel>
              <NodeOffRow inPanel desc={t("pq.create.needsNode")} />
            </Panel>
          )}
          {nodeNow === "syncing" && (
            <Panel>
              <CardRow
                inPanel
                tone="info"
                icon={RefreshCw}
                title={
                  syncProgress(node) > 0
                    ? `${t("wallet.send.syncingTitle")} · ${formatPercent(syncProgress(node))}`
                    : t("wallet.send.syncingTitle")
                }
                desc={t("pq.create.waitSync")}
              />
            </Panel>
          )}
          {error && <Notice tone="critical">{error}</Notice>}
          <StepFooter onBack={onBack}>
            <button
              type="button"
              className="btn btn-primary"
              disabled={busy || nodeNow !== "synced"}
              autoFocus
              onClick={async () => {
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
              <CardRow
                tone="info"
                icon={Loader2}
                title={t("pq.create.checking")}
                desc={
                  progress?.stage === "signatures"
                    ? t("pq.create.progressSignatures", { done: progress.done, total: progress.total })
                    : progress?.stage === "dryRun"
                      ? t("pq.create.progressDryRun")
                      : t("pq.create.checkingDesc")
                }
              />
            ) : (
              <CardRow
                tone="critical"
                icon={OctagonAlert}
                title={t("pq.create.failed")}
                desc={error ?? t("pq.create.failedDesc")}
              />
            )}
          </CardRows>
          {/* The signatures, one by one, then the dry run's last stretch */}
          {busy && (
            <Meter
              live
              label={t("pq.create.checking")}
              value={
                progress?.stage === "signatures" && progress.total > 0
                  ? (progress.done / progress.total) * 0.9
                  : progress?.stage === "dryRun"
                    ? 0.95
                    : undefined
              }
            />
          )}
          {!busy && (
            <StepFooter
              onBack={() => {
                setError(null);
                setStage("confirm");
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
