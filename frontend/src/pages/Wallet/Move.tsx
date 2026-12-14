import { useEffect, useState } from "react";
import { Lock } from "lucide-react";
import { api, type PQMove } from "../../lib/api";
import { formatInt } from "../../lib/format";
import { useFinalDepth } from "../../lib/finality";
import { useNode } from "../../lib/live";
import { useT } from "../../i18n";
import { Notice } from "../../components/ui/bits";
import { Panel } from "../../components/ui/Panel";
import { StepMark, type StepState } from "../../components/ui/StepMark";

/** useMove is the move into a quantum-safe account in progress, read again with each block; null when there's none. */
export function useMove(): PQMove | null {
  const head = useNode()?.currentBlock ?? 0;
  const [move, setMove] = useState<PQMove | null>(null);
  useEffect(() => {
    api.pqMoveStatus().then(setMove, () => setMove(null));
  }, [head]);
  return move && move.into ? move : null;
}

/**
 * MoveSteps are a move's steps (implementation plan §4.4): Checking and
 * activating, Moving your funds, its confirmations toward the number set,
 * Done; those behind ticked off, the one at hand marked. Inline, they run
 * across a card's row; otherwise one under another.
 */
export function MoveSteps({ move, label, inline }: { move: PQMove; label: string; inline?: boolean }) {
  const t = useT();
  const finalDepth = useFinalDepth();
  const order = ["activating", "moving", "finalizing", "done"] as const;
  const at = order.indexOf(move.stage === "" ? "activating" : move.stage);
  const steps = [
    t("pq.move.step.activating"),
    t("pq.move.step.moving"),
    move.stage === "finalizing"
      ? t("wallet.tx.finalizing", { n: formatInt(move.confirmations), total: formatInt(finalDepth) })
      : t("pq.move.step.finalizing"),
    t("pq.move.step.done"),
  ];
  const state = (i: number): StepState => (i < at || move.stage === "done" ? "done" : i === at ? "current" : "todo");
  return (
    <ol
      aria-label={label}
      className={
        inline
          ? "flex flex-wrap items-center gap-x-4 gap-y-1.5 text-foreground"
          : "flex flex-col gap-2.5 text-foreground"
      }
    >
      {steps.map((step, i) => (
        <li
          key={i}
          className={`flex items-center tabular-nums ${inline ? "gap-1.5" : "gap-2.5"} ${i > at ? "text-muted-foreground" : ""}`}
          aria-current={i === at ? "step" : undefined}
        >
          <StepMark state={state(i)} size={inline ? 16 : 18} />
          {step}
        </li>
      ))}
    </ol>
  );
}

/** LockNow locks the wallet, which a move otherwise keeps unlocked; the move waits for the next unlock. */
export function LockNow() {
  const t = useT();
  return (
    <button type="button" className="btn btn-tinted shrink-0" onClick={() => api.walletLock().catch(() => {})}>
      <Lock className="size-3.5" />
      {t("pq.move.lockNow")}
    </button>
  );
}

/**
 * MoveProgress is a move of standard accounts' LAX into a quantum-safe
 * account, as the upgrade flow's last step shows it: its steps, and while
 * it runs, that the wallet stays unlocked, with Lock now. It survives
 * restarts: the move is the backend's.
 */
export function MoveProgress({ move }: { move: PQMove }) {
  const t = useT();
  return (
    <div className="flex flex-col gap-3">
      <Panel className="p-4">
        <MoveSteps move={move} label={t("pq.move.progress")} />
      </Panel>
      {move.stage !== "done" && (
        <Notice tone="info" action={<LockNow />}>
          {t("pq.move.staysUnlocked")}
        </Notice>
      )}
    </div>
  );
}
