import { useEffect, useState } from "react";
import { Check, Loader2, Lock } from "lucide-react";
import { api, type PQMove } from "../../lib/api";
import { formatInt } from "../../lib/format";
import { FINAL_DEPTH } from "../../lib/finality";
import { useNode } from "../../lib/live";
import { useT } from "../../i18n";
import { Notice } from "../../components/ui/bits";
import { Panel } from "../../components/ui/Panel";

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
 * MoveProgress is a move of plain accounts' LAX into a quantum-safe account
 * (implementation plan §4.4): Checking and activating, Moving your funds,
 * Finalizing toward 12 blocks, Done. It survives restarts: the move is
 * the backend's. While it runs the wallet doesn't lock itself; "Lock now"
 * still does, and the move waits for the next unlock.
 */
export function MoveProgress({ move }: { move: PQMove }) {
  const t = useT();
  const order = ["activating", "moving", "finalizing", "done"] as const;
  const at = order.indexOf(move.stage === "" ? "activating" : move.stage);
  const steps = [
    t("pq.move.step.activating"),
    t("pq.move.step.moving"),
    move.stage === "finalizing"
      ? t("wallet.tx.finalizing", { n: formatInt(move.confirmations), total: formatInt(FINAL_DEPTH) })
      : t("pq.move.step.finalizing"),
    t("pq.move.step.done"),
  ];
  return (
    <div className="flex flex-col gap-3">
      <Panel className="flex flex-col gap-3 p-4">
        <ol className="flex flex-col gap-2.5" aria-label={t("pq.move.progress")}>
          {steps.map((label, i) => (
            <li
              key={i}
              className={`flex items-center gap-2.5 ${i > at ? "text-muted-foreground" : ""}`}
              aria-current={i === at ? "step" : undefined}
            >
              {i < at || move.stage === "done" ? (
                <Check className="size-4 text-good-ink" />
              ) : i === at ? (
                <Loader2 className="size-4 animate-spin text-info-ink" />
              ) : (
                <span className="size-4 rounded-full border border-border" />
              )}
              {label}
            </li>
          ))}
        </ol>
      </Panel>
      {move.stage !== "done" && (
        <Notice
          tone="info"
          action={
            <button type="button" className="btn btn-tinted" onClick={() => api.walletLock().catch(() => {})}>
              <Lock className="size-3.5" />
              {t("pq.move.lockNow")}
            </button>
          }
        >
          {t("pq.move.staysUnlocked")}
        </Notice>
      )}
    </div>
  );
}
