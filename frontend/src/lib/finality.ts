import { useEffect, useMemo, useState } from "react";
import { api, CONFIG_UPDATED_EVENT } from "./api";
import { useLang } from "../i18n";

/**
 * How many blocks deep a transaction must be before the wallet counts it
 * final, unless the user sets another in Settings (GUIConfig.confirmations,
 * backend pq.DefaultConfirmations). One pool mines most of Parallax's
 * blocks and could replace recent ones (docs/virtual-sphincsplus-spec.md §15): more is
 * safer, each block about 10 minutes.
 */
export const DEFAULT_CONFIRMATIONS = 3;
export const MIN_CONFIRMATIONS = 1;
export const MAX_CONFIRMATIONS = 100;

/** About how long a block takes, in minutes. */
const BLOCK_MINUTES = 10;

/** confirmationsOf is how deep a block is under a head, counting itself; 0 above it. */
export function confirmationsOf(block: number, head: number): number {
  return block <= 0 || head < block ? 0 : head - block + 1;
}

// The setting, read once for the whole app and again as Settings saves
let current = DEFAULT_CONFIRMATIONS;
const listeners = new Set<(n: number) => void>();
let watching = false;

function watch() {
  if (watching) return;
  watching = true;
  const read = () =>
    api.getConfig().then(
      (c) => {
        const n = c.confirmations && c.confirmations > 0 ? c.confirmations : DEFAULT_CONFIRMATIONS;
        if (n === current) return;
        current = n;
        listeners.forEach((f) => f(n));
      },
      () => {},
    );
  read();
  window.addEventListener(CONFIG_UPDATED_EVENT, read);
}

/** useFinalDepth is how many confirmations make a transaction final: the user's setting. */
export function useFinalDepth(): number {
  const [depth, setDepth] = useState(current);
  useEffect(() => {
    watch();
    listeners.add(setDepth);
    setDepth(current);
    return () => {
      listeners.delete(setDepth);
    };
  }, []);
  return depth;
}

/**
 * finalTime is about how long that many confirmations take, in the
 * interface's language: "30 minutes", "2 hours". It fills the {time} of
 * the strings that say when something is final.
 */
export function finalTime(lang: string, depth: number): string {
  const minutes = depth * BLOCK_MINUTES;
  if (minutes < 90) {
    return new Intl.NumberFormat(lang, { style: "unit", unit: "minute", unitDisplay: "long" }).format(minutes);
  }
  return new Intl.NumberFormat(lang, { style: "unit", unit: "hour", unitDisplay: "long" }).format(
    Math.round(minutes / 60),
  );
}

/** useFinality is the confirmations that make a transaction final, and about how long they take ({time}). */
export function useFinality(): { depth: number; time: string } {
  const depth = useFinalDepth();
  const { lang } = useLang();
  const time = useMemo(() => finalTime(lang, depth), [lang, depth]);
  return { depth, time };
}
