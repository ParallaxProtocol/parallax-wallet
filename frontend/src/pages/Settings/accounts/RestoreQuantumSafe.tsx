import { useEffect, useId, useState } from "react";
import { motion } from "motion/react";
import { KeyRound, Loader2, OctagonAlert, ScrollText } from "lucide-react";
import { api, type PQRestoreRequest, type PQRestoreResult } from "../../../lib/api";
import { useStagger } from "../../../lib/motion";
import { useWallet } from "../../../lib/wallet";
import { formatInt } from "../../../lib/format";
import { useT } from "../../../i18n";
import { Notice } from "../../../components/ui/bits";
import { Panel, Rows } from "../../../components/ui/Panel";
import { Pill } from "../../../components/ui/Pill";
import { CardRow, CardRows } from "../../../components/ui/CardRow";
import { DrawnCheck, PasswordInput } from "../../Wallet/common";
import { useBusy } from "../../Wallet/accountActions";
import { PhraseInput } from "../../Wallet/Phrase";
import { PHRASE_LENGTHS } from "../../Wallet/PhraseImport";
import { Group, Reveal } from "../fields";
import { FieldRow, SettingsFlow, Step, StepFooter, ToggleRow } from "./flow";
import { ChoiceRow } from "./common";

type Stage = "source" | "phrase" | "search" | "done";

/**
 * RestoreQuantumSafe finds the quantum-safe accounts a recovery phrase
 * made (PQ-ACCOUNT-SPEC.md §6.3), from a phrase already in the wallet or
 * one typed back: every contract version is searched, and the phrase's
 * fingerprint is shown to check against the one written down. A typed
 * phrase is kept only if it made any.
 */
export function RestoreQuantumSafe({ lead, onBack, onDone }: { lead: string; onBack: () => void; onDone: () => void }) {
  const t = useT();
  const { info } = useWallet();
  const stagger = useStagger();
  const phraseId = useId();
  const [stage, setStage] = useState<Stage>("source");
  const [words, setWords] = useState("");
  const [advanced, setAdvanced] = useState(false);
  const [passphrase, setPassphrase] = useState("");
  const [typed, setTyped] = useState(false);
  const [result, setResult] = useState<PQRestoreResult | null>(null);
  const { busy, error, setError, run } = useBusy();

  // Nothing typed here outlives the page
  useEffect(
    () => () => {
      setWords("");
      setPassphrase("");
    },
    [],
  );

  const steps = typed
    ? [
        lead,
        t("pq.restore.step.source"),
        t("wallet.create.step.phrase"),
        t("pq.restore.step.search"),
        t("pq.restore.step.done"),
      ]
    : [lead, t("pq.restore.step.source"), t("pq.restore.step.search"), t("pq.restore.step.done")];
  const at = (s: Stage) =>
    (typed ? { source: 1, phrase: 2, search: 3, done: 4 } : { source: 1, phrase: 1, search: 2, done: 3 })[s];
  const count = words.trim() ? words.trim().split(/\s+/).length : 0;
  const wordsOk = PHRASE_LENGTHS.includes(count) && (!advanced || !!passphrase);

  const restore = async (req: PQRestoreRequest) => {
    setStage("search");
    const r = await run(() => api.pqRestore(req));
    if (r) {
      setWords("");
      setPassphrase("");
      setResult(r);
      setStage("done");
    }
  };

  if (stage === "source") {
    const phrases = info?.seeds ?? [];
    return (
      <SettingsFlow title={t("pq.restore.title")} steps={steps} current={at("source")}>
        <Step>
          <Group title={t("pq.restore.sourceTitle")} desc={t("pq.restore.sourceDesc")}>
            <Panel className="overflow-hidden">
              <motion.ul {...stagger} className="divide-y divide-border">
                <ChoiceRow
                  icon={KeyRound}
                  title={t("pq.restore.typed")}
                  desc={t("pq.restore.typedDesc")}
                  onClick={() => {
                    setTyped(true);
                    setStage("phrase");
                  }}
                />
                {phrases.map((p) => (
                  <ChoiceRow
                    key={p.id}
                    icon={ScrollText}
                    title={p.name}
                    desc={t("pq.restore.inWalletDesc")}
                    onClick={() => {
                      setTyped(false);
                      restore({ seedId: p.id });
                    }}
                  />
                ))}
              </motion.ul>
            </Panel>
          </Group>
          <StepFooter onBack={onBack}>{null}</StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "phrase") {
    return (
      <SettingsFlow title={t("pq.restore.title")} steps={steps} current={at("phrase")}>
        <Step onSubmit={() => wordsOk && !busy && restore({ words, passphrase: advanced ? passphrase : "" })}>
          <Group title={t("wallet.import.phraseLabel")} desc={t("pq.restore.phraseLead")}>
            <Panel className="p-4">
              <label htmlFor={phraseId} className="sr-only">
                {t("wallet.import.phraseLabel")}
              </label>
              <PhraseInput id={phraseId} value={words} onChange={setWords} />
            </Panel>
          </Group>
          <Group title={t("wallet.passphrase.label")}>
            <Rows>
              <ToggleRow
                title={t("wallet.passphrase.importToggle")}
                desc={t("wallet.passphrase.importToggleDesc")}
                checked={advanced}
                onChange={setAdvanced}
              />
              <Reveal show={advanced}>
                <FieldRow label={t("wallet.passphrase.label")} desc={t("wallet.passphrase.importHint")}>
                  {(id) => <PasswordInput id={id} value={passphrase} onChange={setPassphrase} autoFocus />}
                </FieldRow>
              </Reveal>
            </Rows>
          </Group>
          <StepFooter onBack={() => setStage("source")}>
            <button type="submit" className="btn btn-primary" disabled={busy || !wordsOk}>
              {t("pq.restore.cta")}
            </button>
          </StepFooter>
        </Step>
      </SettingsFlow>
    );
  }

  if (stage === "search") {
    return (
      <SettingsFlow title={t("pq.restore.step.search")} steps={steps} current={at("search")}>
        <Step>
          <CardRows>
            {busy ? (
              <CardRow
                tone="info"
                icon={Loader2}
                title={t("pq.restore.searching")}
                desc={t("pq.restore.searchingDesc")}
              />
            ) : (
              <CardRow tone="critical" icon={OctagonAlert} title={t("pq.restore.failed")} desc={error ?? ""} />
            )}
          </CardRows>
          {!busy && (
            <StepFooter
              onBack={() => {
                setError(null);
                setStage(typed ? "phrase" : "source");
              }}
            >
              {null}
            </StepFooter>
          )}
        </Step>
      </SettingsFlow>
    );
  }

  const accounts = result?.accounts ?? [];
  const restoring = accounts.some((a) => a.restore === "cancel");
  return (
    <SettingsFlow title={t("pq.restore.step.done")} steps={steps} current={at("done")}>
      <Step>
        <div className="flex flex-col items-center gap-3 py-4 text-center">
          <span className="scale-125">
            <DrawnCheck />
          </span>
          <h2 className="text-xl font-semibold">{t("pq.restore.found", { n: formatInt(accounts.length) })}</h2>
          <p className="max-w-md text-muted-foreground">
            {t("pq.restore.fingerprint")} <span className="font-mono text-foreground">{result?.fingerprint}</span>
          </p>
          <p className="max-w-md text-sm text-muted-foreground">{t("pq.restore.fingerprintDesc")}</p>
        </div>
        <Panel className="flex flex-col divide-y divide-border">
          {accounts.map((a) => (
            <div key={a.id} className="flex items-center gap-3 px-4 py-3">
              <span className="min-w-0 flex-1 truncate">
                {a.name || t("pq.restore.accountN", { n: formatInt(a.index + 1) })}
              </span>
              {a.state === "watch" ? (
                <Pill tone="warn">{t("pq.state.watch")}</Pill>
              ) : (
                <Pill tone={a.state === "deployed" ? "good" : "neutral"}>
                  {a.state === "deployed" ? t("pq.badge") : t(`pq.state.${a.state}`)}
                </Pill>
              )}
            </div>
          ))}
        </Panel>
        {(result?.known ?? 0) > 0 && (
          <p className="text-sm text-muted-foreground">{t("pq.restore.known", { n: formatInt(result!.known) })}</p>
        )}
        {restoring && <Notice tone="info">{t("pq.restore.cancelNote")}</Notice>}
        <StepFooter>
          <button type="button" className="btn btn-primary" onClick={onDone} autoFocus>
            {t("pq.restore.toAccounts")}
          </button>
        </StepFooter>
      </Step>
    </SettingsFlow>
  );
}
