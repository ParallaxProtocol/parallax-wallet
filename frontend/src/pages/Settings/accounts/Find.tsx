import { useEffect, useState } from "react";
import { Loader2 } from "lucide-react";
import { api, SeedCandidate, SeedInfo, SeedScheme, walletError } from "../../../lib/api";
import { useWallet } from "../../../lib/wallet";
import { useT } from "../../../i18n";
import { useBusy, usePhraseNames } from "../../Wallet/accountActions";
import { type Found, pickKey, picksOf } from "../../Wallet/PhraseImport";
import { useDrillBack } from "./flow";
import { BATCH, PhrasePicker } from "./Picker";
import { QuantumSafeFound, usePQPicks, type QuantumSafeLook } from "./QuantumSafeFound";

/** usedNotInWallet picks the accounts of a batch that hold something and aren't in the wallet yet. */
const usedNotInWallet = (batch: SeedCandidate[]) => batch.filter((c) => c.used && !c.inWallet).map(pickKey);

/**
 * addedToWallet marks the accounts just added as in the wallet, so that
 * trying again after a later step failed (the quantum-safe accounts')
 * doesn't add them twice: it takes them off what's picked, and they show
 * as in the wallet.
 */
export function addedToWallet(
  found: Found,
  picked: Set<string>,
  setFound: (f: (found: Found) => Found) => void,
  setPicked: (f: (picked: Set<string>) => Set<string>) => void,
) {
  // What picksOf made the picks of: those picked, never a reserved one
  const added = new Set(
    Object.values(found)
      .flat()
      .filter((c) => !c.reserved && picked.has(pickKey(c)))
      .map(pickKey),
  );
  setFound((f) => {
    const mark = (cs: SeedCandidate[]) => cs.map((c) => (added.has(pickKey(c)) ? { ...c, inWallet: true } : c));
    return { standard: mark(f.standard), ledgerlive: mark(f.ledgerlive), legacy: mark(f.legacy) };
  });
  setPicked((p) => new Set([...p].filter((k) => !added.has(k))));
}

/**
 * FindAccounts brings in more of the accounts a recovery phrase in the
 * wallet holds, picked from a PhrasePicker (which reads the first ones as
 * it opens) and added from its accounts' header, with the quantum-safe
 * accounts it made, picked below them (QuantumSafeFound).
 */
export function FindAccounts({ seed, onLeave, onDone }: { seed: SeedInfo; onLeave: () => void; onDone: () => void }) {
  const t = useT();
  const wallet = useWallet();
  const phraseNames = usePhraseNames();
  const [found, setFound] = useState<Found>({ standard: [], ledgerlive: [], legacy: [] });
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [pqLook, setPQLook] = useState<QuantumSafeLook>({ done: false });
  const pq = usePQPicks(pqLook);
  const { busy, error, setError, run } = useBusy();
  useDrillBack(onLeave);

  /** scan reads a batch of a scheme, and picks the used accounts in it not yet in the wallet. */
  const scan = async (s: SeedScheme, from: number) => {
    setError(null);
    try {
      const batch = await api.walletScanWalletSeed(seed.id, s, from, BATCH);
      setFound((f) => ({
        ...f,
        [s]: [...f[s].filter((c) => c.index < from), ...batch, ...f[s].filter((c) => c.index >= from + batch.length)],
      }));
      setPicked((p) => new Set([...p, ...usedNotInWallet(batch)]));
    } catch (e) {
      setError(walletError(e, t));
    }
  };
  const picks = picksOf(found, picked);
  const toggle = (c: SeedCandidate) =>
    setPicked((p) => {
      const next = new Set(p);
      if (next.has(pickKey(c))) next.delete(pickKey(c));
      else next.add(pickKey(c));
      return next;
    });

  // Once the look has asked the network, whether the phrase's Ledger Live
  // accounts at its quantum-safe accounts' ECDSA legs' paths are kept for
  // them is known (backend seed.go, legsTaken): those read before then are
  // read again for that alone, what the user ticked staying as it was, but
  // one now kept can't stay ticked
  const pqRan = pqLook.done && !!pqLook.ran;
  const ledgerRead = found.ledgerlive.length;
  useEffect(() => {
    if (!pqRan || ledgerRead === 0) return;
    let alive = true;
    (async () => {
      try {
        for (let from = 0; from < ledgerRead; from += BATCH) {
          const batch = await api.walletScanWalletSeed(seed.id, "ledgerlive", from, BATCH);
          if (!alive) return;
          const reserved = new Map(batch.map((c) => [c.index, !!c.reserved]));
          setFound((f) => ({
            ...f,
            ledgerlive: f.ledgerlive.map((c) =>
              reserved.has(c.index) ? { ...c, reserved: reserved.get(c.index) } : c,
            ),
          }));
          setPicked((p) => {
            const next = new Set(p);
            for (const c of batch) if (c.reserved) next.delete(pickKey(c));
            return next;
          });
        }
      } catch (e) {
        if (alive) setError(walletError(e, t));
      }
    })();
    return () => {
      alive = false;
    };
    // Only as the look comes in: the batches read later know already
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pqRan, seed.id]);

  const pqPicks = pq.picks.map((a) => a.address);
  return (
    <>
      <PhrasePicker
        found={found}
        picked={picked}
        onToggle={toggle}
        onScan={scan}
        error={error}
        aside={
          <>
            <span className="text-sm text-muted-foreground tabular-nums">
              {t("wallet.import.picked", { n: picks.length + pqPicks.length })}
            </span>
            <button
              type="button"
              className="btn btn-primary btn-sm"
              disabled={busy || (picks.length === 0 && pqPicks.length === 0)}
              onClick={async () => {
                const acc = await run(async () => {
                  const named = phraseNames(picks, pqPicks.length);
                  if (picks.length > 0) {
                    await api.walletAddSeedAccounts(seed.id, named.picks);
                    // Added: a retry, should the quantum-safe ones fail, does only those, named after these
                    addedToWallet(found, picked, setFound, setPicked);
                    await wallet.refresh();
                  }
                  if (pqPicks.length > 0) await api.pqRestore({ seedId: seed.id, names: named.pq, pick: pqPicks });
                  return true;
                });
                if (acc) {
                  await wallet.refresh();
                  onDone();
                }
              }}
            >
              {busy && <Loader2 className="size-3.5 animate-spin" />}
              {t("wallet.accounts.add")}
            </button>
          </>
        }
        extra={
          <QuantumSafeFound req={{ seedId: seed.id }} onLook={setPQLook} picked={pq.picked} onToggle={pq.toggle} />
        }
      />
    </>
  );
}
