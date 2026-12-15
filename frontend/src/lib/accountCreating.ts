import { useEffect, useState } from "react";
import { api, onEvent, walletError, type PQCreateProgress } from "./api";

/**
 * An account being made from a phrase in the wallet, native or Virtual
 * SPHINCS+: its phrase's group shows it as a row until it's made, a
 * Virtual SPHINCS+ one with how far its checks have come (backend
 * PQCreate, docs/virtual-sphincsplus-spec.md §16.2), and the error if it fails. Kept
 * here, outside the page, so it carries on as Settings changes section or
 * closes. One at a time.
 */
export type AccountCreating = {
  kind: "native" | "pq";
  seedId: string;
  /** The name it's made with. */
  name: string;
  progress: PQCreateProgress | null;
  /** Why it wasn't made: the row offers to try again. */
  error?: string;
};

let current: AccountCreating | null = null;
const listeners = new Set<(c: AccountCreating | null) => void>();
let stopEvents: (() => void) | null = null;

function set(next: AccountCreating | null) {
  current = next;
  listeners.forEach((f) => f(next));
}

/** useAccountCreating is the account being made, or the one that failed, if any. */
export function useAccountCreating(): AccountCreating | null {
  const [state, setState] = useState(current);
  useEffect(() => {
    listeners.add(setState);
    setState(current);
    return () => {
      listeners.delete(setState);
    };
  }, []);
  return state;
}

/**
 * startAccountCreate makes an account of kind from a phrase in the
 * wallet, named name: its row shows until refresh, after it's made, has
 * the account in the list. Nothing starts while one is being made. The
 * new account's id, or null if none was made (the error is kept for its
 * row).
 */
export async function startAccountCreate(
  kind: AccountCreating["kind"],
  seedId: string,
  name: string,
  t: (k: string, v?: Record<string, string | number>) => string,
  refresh: () => Promise<void>,
): Promise<string | null> {
  if (current && !current.error) return null;
  set({ kind, seedId, name, progress: null });
  stopEvents?.();
  stopEvents = onEvent<PQCreateProgress>("pq-create", (p) => {
    if (current && !current.error) set({ ...current, progress: p });
  });
  try {
    const made = kind === "pq" ? await api.pqCreate({ seedId, name }) : await api.walletDeriveAccount(seedId, name);
    // The account's own row takes the place of this one
    await refresh();
    set(null);
    return made.id;
  } catch (e) {
    set({ kind, seedId, name, progress: null, error: walletError(e, t) });
    return null;
  } finally {
    stopEvents?.();
    stopEvents = null;
  }
}

/** dismissAccountCreate drops a failed attempt's row. */
export function dismissAccountCreate() {
  if (current?.error) set(null);
}
