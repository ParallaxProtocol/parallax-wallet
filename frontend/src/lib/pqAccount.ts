import { useCallback, useEffect, useState } from "react";
import { api, walletError, type PQAccount, type PQCall, type PQIntent, type WalletAccount } from "./api";
import { isAddress, sameAddress } from "./format";
import { useNode } from "./live";
import { useT } from "../i18n";

// The wallet's quantum-safe accounts, read once for every part of the app
// showing one (the Overview's card, its Pending section, the Send review):
// what one reads, or is told changed, all see at once. Read again with
// each block, and when anything is done to one here (reload)
let current: PQAccount[] | null = null;
let failed: unknown = null;
// Only the newest read counts: one overtaken by a later one is dropped
let started = 0;
let applied = 0;
// The block last read at: every part showing one asks with each block, read once
let readAt = -1;
const listeners = new Set<() => void>();

function read(): Promise<void> {
  const at = ++started;
  const settle = (list: PQAccount[] | null, error: unknown) => {
    if (at < applied) return;
    applied = at;
    if (list) current = list;
    failed = error;
    listeners.forEach((f) => f());
  };
  return api.pqAccounts().then(
    (list) => settle(list, null),
    (e: unknown) => settle(null, e),
  );
}

/**
 * usePQAccount reads a quantum-safe account's state and balance, again
 * with each block (the backend's own engine follows activations
 * meanwhile) and after anything done to it here. Every part of the app
 * showing it shares one read: reload, from any of them, updates all
 * (a fee reserve funded from the card is on its way in the Pending
 * section too).
 */
export function usePQAccount(id: string) {
  const t = useT();
  const head = useNode()?.currentBlock ?? 0;
  const [, setSeen] = useState(0);
  useEffect(() => {
    const f = () => setSeen((n) => n + 1);
    listeners.add(f);
    return () => {
      listeners.delete(f);
      // Nothing shows one any more (the wallet locked, or another page): not kept, a read on its way dropped
      if (listeners.size === 0) {
        current = null;
        failed = null;
        readAt = -1;
        applied = ++started;
      }
    };
  }, []);
  // Read with each block once, for all; an account not read yet (made since), at once
  useEffect(() => {
    if (head === readAt && current?.some((a) => a.id === id)) return;
    readAt = head;
    read();
  }, [id, head]);
  const reload = useCallback(() => read(), []);
  const account = current?.find((a) => a.id === id) ?? null;
  const error = failed ? walletError(failed, t) : null;
  return { account, error, reload };
}

/**
 * notMadeKey is how one payment not made is put away once read: by its
 * account, the record it's shown by (a nonce can carry more than one: an
 * expired one's, then the next one signed at it) and which of its
 * payments it is, by the ID the backend gives it (PQCall.id), which stays
 * the same as others come off the list; a foreign record's, by its place,
 * which doesn't change. Send again on its row carries it to the Send page,
 * which puts it away once the payment is sent again (putAwayNotMade).
 */
export const notMadeKey = (id: string, p: PQIntent, c: PQCall, i: number) =>
  `pq.${p.foreign ? "foreign" : "notMade"}.${id}.${p.record}.${c.id ?? i}`;

const NOT_MADE_KEY = /^pq\.(?:foreign|notMade)\.([^.]+)\.0x[0-9a-fA-F]{64}\.(?:\d+|[0-9a-f]{16})$/;

/** putAwayNotMade puts a payment not made away (notMadeKey); nothing for anything else. */
export function putAwayNotMade(key: string) {
  if (NOT_MADE_KEY.test(key)) localStorage.setItem(key, "1");
}

/** notMadeAccount is the account a payment not made is of, by its key (notMadeKey); null for anything else. */
export function notMadeAccount(key: string): string | null {
  return NOT_MADE_KEY.exec(key)?.[1] ?? null;
}

/**
 * useQuantumSafe tells which of addresses are quantum-safe accounts, for
 * a badge: the wallet's own by their kind, anyone's activated one by its
 * code on the chain (QuantumSafeAddresses), asked again as blocks come in
 * so one activated meanwhile is badged too. Nothing is told without the
 * node.
 */
export function useQuantumSafe(addresses: string[], own: WalletAccount[] = []): (address: string) => boolean {
  const head = useNode()?.currentBlock ?? 0;
  const [found, setFound] = useState<ReadonlySet<string>>(new Set());
  const key = [...new Set(addresses.map((a) => a.toLowerCase()).filter(isAddress))].sort().join(",");
  useEffect(() => {
    if (!key) return;
    let live = true;
    api
      .quantumSafeAddresses(key.split(","))
      .then((got) => {
        if (!live) return;
        const next = new Set(got.map((a) => a.toLowerCase()));
        setFound((prev) => (prev.size === next.size && [...next].every((a) => prev.has(a)) ? prev : next));
      })
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [key, head]);
  return useCallback(
    (address: string) =>
      found.has(address.toLowerCase()) || own.some((a) => a.kind === "pq" && sameAddress(a.address, address)),
    [found, own],
  );
}
