import { useState, type ReactNode } from "react";
import { motion } from "motion/react";
import { Eye, FileKey2, KeyRound, Plus, ScrollText, ShieldCheck, Usb } from "lucide-react";
import { useNavigate } from "react-router-dom";
import { useSettingsSheet } from "../../../lib/settingsSheet";
import { usePageSwap, useStagger } from "../../../lib/motion";
import { useOfflineMode } from "../../../lib/offline";
import { useT } from "../../../i18n";
import { Panel } from "../../../components/ui/Panel";
import { Group } from "../fields";
import { CreateKey, CreateWallet, phraseSteps } from "./Create";
import { CreateQuantumSafe } from "./CreateQuantumSafe";
import { RestoreQuantumSafe } from "./RestoreQuantumSafe";
import { ImportKey, PhraseImport } from "./Import";
import { AddWatchOnly } from "./WatchOnly";
import { HardwareImport } from "./Hardware";
import { SettingsFlow, useDrillBack } from "./flow";
import { ChoiceRow } from "./common";

/**
 * AddAccounts makes new accounts from Settings, their keys made here: a
 * choice of under a new recovery phrase or as a single key, laid out as a
 * Settings group, then the flow that makes them. Another account from a
 * phrase the wallet has is added from that phrase's group; accounts from
 * elsewhere come in by ImportAccounts.
 */
export function AddAccounts({ onLeave, onDone }: { onLeave: () => void; onDone: () => void }) {
  const t = useT();
  const navigate = useNavigate();
  const sheet = useSettingsSheet();
  const [kind, setKind] = useState<"phrase" | "key" | "pq" | null>(null);
  const back = () => setKind(null);

  const lead = t("wallet.create.step.type");
  // Before a choice, the progress is the recommended one's: a new phrase
  const steps = phraseSteps(t, lead);
  return (
    <Swap kind={kind}>
      {kind === "pq" ? (
        <CreateQuantumSafe
          lead={lead}
          onBack={back}
          onDone={() => {
            onDone();
            // Its Receive is a page of its own, under Settings: close them first
            sheet.setOpen(false);
            navigate("/quantum-safe");
          }}
        />
      ) : kind === "phrase" ? (
        <CreateWallet lead={lead} onBack={back} onDone={onDone} />
      ) : kind === "key" ? (
        <CreateKey lead={lead} onBack={back} onDone={onDone} />
      ) : (
        <Choices
          title={t("wallet.create.kindTitle")}
          desc={t("wallet.accounts.addDesc")}
          steps={steps}
          onLeave={onLeave}
        >
          {/* Recommended from launch (implementation plan W6) */}
          <ChoiceRow
            icon={ShieldCheck}
            title={t("pq.create.kind")}
            desc={t("pq.create.kindDesc")}
            badge={t("wallet.create.recommended")}
            onClick={() => setKind("pq")}
          />
          <ChoiceRow
            icon={Plus}
            title={t("wallet.create.kind.phrase")}
            desc={t("wallet.create.kind.phraseDescAny")}
            onClick={() => setKind("phrase")}
          />
          <ChoiceRow
            icon={KeyRound}
            title={t("wallet.add.newKey")}
            desc={t("wallet.create.kind.keyDesc")}
            onClick={() => setKind("key")}
          />
        </Choices>
      )}
    </Swap>
  );
}

/**
 * ImportAccounts brings in accounts that exist elsewhere: a recovery phrase
 * and the accounts it holds, a single key (from a keystore file or typed
 * in), the accounts a Ledger or Trezor holds, their keys staying on it, or
 * the address alone of one whose key stays on an offline signer.
 */
export function ImportAccounts({
  initial = null,
  onLeave,
  onDone,
}: {
  /** The source to open at, rather than the choice of one (Back still comes to the choice). */
  initial?: "phrase" | "key" | "hardware" | "watch" | "pq" | null;
  onLeave: () => void;
  onDone: () => void;
}) {
  const t = useT();
  const offline = useOfflineMode();
  const [kind, setKind] = useState<"phrase" | "key" | "hardware" | "watch" | "pq" | null>(initial);
  const navigate = useNavigate();
  const sheet = useSettingsSheet();
  const back = () => setKind(null);

  const lead = t("wallet.import.step.source");
  // Before a choice, the progress is the most usual one's: a phrase
  const steps = [
    lead,
    t("wallet.create.step.phrase"),
    t("wallet.import.step.accounts"),
    t("wallet.create.step.details"),
  ];
  return (
    <Swap kind={kind}>
      {kind === "pq" ? (
        <RestoreQuantumSafe
          lead={lead}
          onBack={back}
          onDone={() => {
            onDone();
            sheet.setOpen(false);
            navigate("/quantum-safe");
          }}
        />
      ) : kind === "phrase" ? (
        <PhraseImport lead={lead} onBack={back} onDone={onDone} />
      ) : kind === "key" ? (
        <ImportKey lead={lead} onBack={back} onDone={onDone} />
      ) : kind === "hardware" ? (
        <HardwareImport lead={lead} onBack={back} onDone={onDone} />
      ) : kind === "watch" ? (
        <AddWatchOnly lead={lead} onLeave={back} onDone={onDone} />
      ) : (
        <Choices
          title={t("wallet.import.step.source")}
          desc={t("wallet.import.choose.desc")}
          steps={steps}
          onLeave={onLeave}
        >
          <ChoiceRow
            icon={ScrollText}
            title={t("wallet.add.importPhrase")}
            desc={t("wallet.import.phraseDesc")}
            onClick={() => setKind("phrase")}
          />
          {!offline && (
            <ChoiceRow
              icon={ShieldCheck}
              title={t("pq.restore.kind")}
              desc={t("pq.restore.kindDesc")}
              onClick={() => setKind("pq")}
            />
          )}
          <ChoiceRow
            icon={FileKey2}
            title={t("wallet.add.importKey")}
            desc={t("wallet.add.importKeyDesc")}
            onClick={() => setKind("key")}
          />
          {/* An offline signer holds keys only; a device's, and following one, are for a wallet online */}
          {!offline && (
            <ChoiceRow
              icon={Usb}
              title={t("wallet.add.hardware")}
              desc={t("wallet.add.hardwareDesc")}
              onClick={() => setKind("hardware")}
            />
          )}
          {!offline && (
            <ChoiceRow
              icon={Eye}
              title={t("wallet.add.watch")}
              desc={t("wallet.add.watchDesc")}
              onClick={() => setKind("watch")}
            />
          )}
        </Choices>
      )}
    </Swap>
  );
}

/**
 * Swap moves between a page of choices and the flow chosen as Settings
 * moves between sections: the one coming in arrives, the one going goes
 * at once. The first shown doesn't arrive, as the drill-in already has.
 */
function Swap({ kind, children }: { kind: string | null; children: ReactNode }) {
  const swap = usePageSwap();
  return (
    <motion.div key={kind ?? "choices"} {...swap}>
      {children}
    </motion.div>
  );
}

/** Choices is a page of ways on, as one Settings group, the first step of the flow it leads to; Escape, like ‹ Accounts, goes back. */
function Choices({
  title,
  desc,
  steps,
  onLeave,
  children,
}: {
  title: string;
  desc: string;
  /** The flow's progress, this choice its first step. */
  steps: string[];
  onLeave: () => void;
  children: ReactNode;
}) {
  const stagger = useStagger();
  useDrillBack(onLeave);
  return (
    <SettingsFlow title={title} steps={steps} current={0}>
      <Group title={title} desc={desc}>
        <Panel className="overflow-hidden">
          <motion.ul {...stagger} className="divide-y divide-border">
            {children}
          </motion.ul>
        </Panel>
      </Group>
    </SettingsFlow>
  );
}
