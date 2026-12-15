import { useEffect, useRef, useState } from "react";
import { motion } from "motion/react";
import { Eye, OctagonAlert, RefreshCw } from "lucide-react";
import { api, BackendError, walletError, type PQRestoreRequest, type PQRestoreResult } from "../../../lib/api";
import { formatBalance, formatInt, formatPercent } from "../../../lib/format";
import { nodeState, syncProgress, useNode } from "../../../lib/live";
import { STAGGER, useStagger } from "../../../lib/motion";
import { usePQAvailable } from "../../../lib/wallet";
import { useT } from "../../../i18n";
import { ActivitySpinner } from "../../../components/ui/ActivitySpinner";
import { AddressAvatar } from "../../../components/ui/AddressAvatar";
import { QuantumSafeBadge } from "../../../components/ui/AccountParts";
import { Pill } from "../../../components/ui/Pill";
import { Panel } from "../../../components/ui/Panel";
import { CardRow } from "../../../components/ui/CardRow";
import { NodeOffRow } from "../../Wallet/common";
import { Group } from "../fields";

/**
 * What a phrase's quantum-safe accounts came to: still being looked for, or
 * how many were found and how many of them come in new; ran, the network
 * was asked (a dry run answered, found any or none), so the phrase's
 * Ledger Live accounts kept for them are known (backend seed.go legsTaken).
 */
export type QuantumSafeLook = { done: false } | { done: true; found: number; fresh: number; ran?: boolean };

/**
 * QuantumSafeFound is the quantum-safe accounts a recovery phrase made
 * (docs/virtual-sphincsplus-spec.md §18), looked for as its standard accounts are
 * picked, in the same flow: nothing to choose, they come in with the
 * phrase. It only looks (a dry run), so nothing is stored until the
 * flow's last step restores them. The phrase's ERC-8499 fingerprint is
 * shown (§6.3), and why an account is watch-only. Nothing shows when the
 * phrase made none, or none can be on this network (none is looked for
 * then, usePQAvailable). While they can't be looked for
 * (the node stopped or syncing, or the look failed) it says so, and that
 * Find accounts on the phrase looks again later; syncing, they're looked
 * for once it's done.
 */
export function QuantumSafeFound({ req, onLook }: { req: PQRestoreRequest; onLook: (l: QuantumSafeLook) => void }) {
  const t = useT();
  const stagger = useStagger();
  const node = useNode();
  const state = nodeState(node);
  const available = usePQAvailable();
  const [result, setResult] = useState<PQRestoreResult | null>(null);
  const [searching, setSearching] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const key = JSON.stringify(req);
  // What a look for this phrase found, kept: a brief flip to syncing (a new
  // block arriving) doesn't drop it, nor skip bringing them in at the end
  const kept = useRef<{ key: string; result: PQRestoreResult | null } | null>(null);
  const found = kept.current?.key === key ? kept.current : null;

  useEffect(() => {
    // Looked already for this phrase: what it found stands
    if (kept.current?.key === key) {
      const r = kept.current.result;
      setSearching(false);
      onLook({ done: true, found: r?.accounts.length ?? 0, fresh: r ? r.accounts.length - r.known : 0, ran: true });
      return;
    }
    setResult(null);
    setError(null);
    // None can be on this network, or not to be looked for yet: the flow
    // goes on without them (saying why, in the second case)
    if (!available || state !== "synced") {
      setSearching(false);
      onLook({ done: true, found: 0, fresh: 0 });
      return;
    }
    let alive = true;
    setSearching(true);
    onLook({ done: false });
    api
      .pqRestore({ ...req, dryRun: true })
      .then(
        (r) => {
          if (!alive) return;
          kept.current = { key, result: r };
          setResult(r);
          onLook({ done: true, found: r.accounts.length, fresh: r.accounts.length - r.known, ran: true });
        },
        (e: unknown) => {
          if (!alive) return;
          // None made, or none can be on this network: nothing to show
          const code = e instanceof BackendError ? e.code : undefined;
          const none = code === "pq.err.nothingFound";
          if (none) kept.current = { key, result: null };
          if (!none && code !== "pq.err.noDeployment") setError(walletError(e, t));
          onLook({ done: true, found: 0, fresh: 0, ran: none });
        },
      )
      .finally(() => alive && setSearching(false));
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, state, available]);

  if (!available) return null;
  // Looked already: what it found, whatever the node does meanwhile
  const shown = found ? found.result : result;
  if (searching && !found) {
    return (
      <Group title={t("pq.title")}>
        <Panel className="flex items-center gap-3.5 px-4 py-3">
          <ActivitySpinner size={18} />
          <span className="flex min-w-0 flex-col">
            <span>{t("pq.restore.searching")}</span>
            <span className="text-sm text-muted-foreground">{t("pq.restore.searchingDesc")}</span>
          </span>
        </Panel>
      </Group>
    );
  }
  // Not looked for: why, and that Find accounts on the phrase looks later
  if (!found && (state !== "synced" || error)) {
    const progress = syncProgress(node);
    return (
      <Group title={t("pq.title")}>
        <Panel>
          {state === "stopped" ? (
            <NodeOffRow inPanel desc={t("pq.restore.needsNode")} />
          ) : state === "syncing" ? (
            <CardRow
              inPanel
              tone="info"
              icon={RefreshCw}
              title={
                progress > 0
                  ? `${t("wallet.send.syncingTitle")} · ${formatPercent(progress)}`
                  : t("wallet.send.syncingTitle")
              }
              desc={t("pq.restore.waitSync")}
            />
          ) : (
            <CardRow
              inPanel
              tone="critical"
              icon={OctagonAlert}
              title={t("pq.restore.failed")}
              desc={t("pq.restore.failedDesc")}
              detail={error}
            />
          )}
        </Panel>
      </Group>
    );
  }
  if (!shown || shown.accounts.length === 0) return null;
  // The phrase's fingerprint in its sentence, wherever the language puts it
  const [before, after = ""] = t("pq.restore.comeIn").split("{fingerprint}");
  const watched = shown.accounts.some((a) => a.state === "watch");
  return (
    <Group
      title={t("pq.title")}
      desc={
        <>
          {before}
          <span className="font-mono text-foreground">{shown.fingerprint}</span>
          {after}
        </>
      }
    >
      <Panel className="overflow-hidden">
        <motion.ul {...stagger} className="divide-y divide-border">
          {shown.accounts.map((a) => (
            <motion.li key={a.id} variants={STAGGER.item} className="flex items-center gap-3.5 px-4 py-3">
              <AddressAvatar address={a.address} size={32} />
              <span className="flex min-w-0 flex-1 items-center gap-2">
                <span className="truncate">{a.name || t("pq.restore.accountN", { n: formatInt(a.index + 1) })}</span>
                {a.state === "deployed" ? (
                  <QuantumSafeBadge />
                ) : (
                  <Pill tone={a.state === "watch" ? "warn" : "neutral"}>{t(`pq.state.${a.state}`)}</Pill>
                )}
              </span>
              {a.balanceWei !== "" && (
                <span className="shrink-0 tabular-nums">
                  {formatBalance(a.balanceWei)} <span className="text-muted-foreground">LAX</span>
                </span>
              )}
            </motion.li>
          ))}
        </motion.ul>
        {/* Why an account is only watched: its pill says what, this says why */}
        {watched && (
          <div className="border-t border-border">
            <CardRow inPanel tone="warn" icon={Eye} title={t("pq.state.watch")} desc={t("pq.restore.watchNote")} />
          </div>
        )}
      </Panel>
    </Group>
  );
}
