import { useEffect, useState } from "react";
import { motion } from "motion/react";
import { api, type PQRestoreRequest, type PQRestoreResult } from "../../../lib/api";
import { formatBalance, formatInt } from "../../../lib/format";
import { useNode } from "../../../lib/live";
import { STAGGER, useStagger } from "../../../lib/motion";
import { useT } from "../../../i18n";
import { ActivitySpinner } from "../../../components/ui/ActivitySpinner";
import { AddressAvatar } from "../../../components/ui/AddressAvatar";
import { QuantumSafeBadge } from "../../../components/ui/AccountParts";
import { Pill } from "../../../components/ui/Pill";
import { Panel } from "../../../components/ui/Panel";
import { Group } from "../fields";

/** What a phrase's quantum-safe accounts came to: still being looked for, or how many came in new. */
export type QuantumSafeLook = { done: false } | { done: true; fresh: number };

/**
 * QuantumSafeFound is the quantum-safe accounts a recovery phrase made
 * (PQ-ACCOUNT-SPEC.md §6.3), looked for as its standard accounts are
 * picked, in the same flow: nothing to choose, they come in with the
 * phrase. It only looks (a dry run), so nothing is stored until the
 * flow's last step restores them. The phrase's fingerprint is shown to
 * check against one written down. Nothing shows when the phrase made
 * none, or the node can't be asked.
 */
export function QuantumSafeFound({ req, onLook }: { req: PQRestoreRequest; onLook: (l: QuantumSafeLook) => void }) {
  const t = useT();
  const stagger = useStagger();
  const running = !!useNode()?.running;
  const [result, setResult] = useState<PQRestoreResult | null>(null);
  const [searching, setSearching] = useState(false);
  const key = JSON.stringify(req);

  useEffect(() => {
    if (!running) {
      onLook({ done: true, fresh: 0 });
      return;
    }
    let alive = true;
    setSearching(true);
    setResult(null);
    onLook({ done: false });
    api
      .pqRestore({ ...req, dryRun: true })
      .then(
        (r) => {
          if (!alive) return;
          setResult(r);
          onLook({ done: true, fresh: r.accounts.length - r.known });
        },
        // None made, or none on this network: nothing to show
        () => alive && onLook({ done: true, fresh: 0 }),
      )
      .finally(() => alive && setSearching(false));
    return () => {
      alive = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, running]);

  if (searching) {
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
  if (!result || result.accounts.length === 0) return null;
  return (
    <Group
      title={t("pq.title")}
      desc={
        <>
          {t("pq.restore.comeIn")} {t("pq.restore.fingerprint")}{" "}
          <span className="font-mono text-foreground">{result.fingerprint}</span>. {t("pq.restore.fingerprintDesc")}
        </>
      }
    >
      <Panel className="overflow-hidden">
        <motion.ul {...stagger} className="divide-y divide-border">
          {result.accounts.map((a) => (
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
      </Panel>
    </Group>
  );
}
