import { useEffect, useState } from "react";
import { api, onEvent, type PayAttention } from "./api";
import { useWallet } from "./wallet";

const NONE: PayAttention = { incoming: 0, fulfilled: 0 };

/**
 * usePayAttention is what waits on the Payments page, for the sidebar's
 * badge (docs/payment-requests-spec.md §13.2): requests to the wallet's
 * accounts not yet answered, and the wallet's own requests paid since the
 * page was last seen. Read again as requests change, and every half
 * minute as they expire; none while locked.
 */
export function usePayAttention(): PayAttention {
  const { info } = useWallet();
  const open = !!info && info.hasPassword && !info.locked;
  const [att, setAtt] = useState<PayAttention>(NONE);
  const [tick, setTick] = useState(0);
  useEffect(() => {
    if (!open) return;
    const id = setInterval(() => setTick((n) => n + 1), 30_000);
    const off = onEvent("payrequests", () => setTick((n) => n + 1));
    return () => {
      clearInterval(id);
      off();
    };
  }, [open]);
  useEffect(() => {
    if (!open) {
      setAtt(NONE);
      return;
    }
    let alive = true;
    api.payAttention().then(
      (a) => alive && setAtt(a ?? NONE),
      () => {},
    );
    return () => {
      alive = false;
    };
  }, [open, tick]);
  return att;
}
