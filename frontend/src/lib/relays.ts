import { useEffect, useState } from "react";
import { api, CONFIG_UPDATED_EVENT } from "./api";

// Whether any relay service is set (GUIConfig.pqRelayers), read once for
// the whole app and again as Settings saves; null until first read
let current: boolean | null = null;
const listeners = new Set<(set: boolean | null) => void>();
let watching = false;

function watch() {
  if (watching) return;
  watching = true;
  const read = () =>
    api.getConfig().then(
      (c) => {
        const set = (c.pqRelayers ?? []).some((u) => u.trim() !== "");
        if (set === current) return;
        current = set;
        listeners.forEach((f) => f(set));
      },
      () => {},
    );
  read();
  window.addEventListener(CONFIG_UPDATED_EVENT, read);
}

/**
 * useRelaysSet reports whether a relay service is set up for quantum-safe
 * accounts' payments (Settings › General › Relay services): without one, an
 * account whose fee reserve can't pay a payment can't send it (null until
 * read).
 */
export function useRelaysSet(): boolean | null {
  const [set, setSet] = useState(current);
  useEffect(() => {
    watch();
    listeners.add(setSet);
    setSet(current);
    return () => {
      listeners.delete(setSet);
    };
  }, []);
  return set;
}
