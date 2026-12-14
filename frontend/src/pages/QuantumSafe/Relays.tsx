import { useEffect, useState } from "react";
import { Loader2, Plus, X } from "lucide-react";
import { api, walletError, type GUIConfig } from "../../lib/api";
import { useT } from "../../i18n";
import { Notice } from "../../components/ui/bits";
import { Panel } from "../../components/ui/Panel";

/** relayURL checks a relay service's address as the backend does: https, or http to an onion service. */
function relayURL(raw: string): boolean {
  try {
    const u = new URL(raw.trim());
    const local = ["localhost", "127.0.0.1", "[::1]"].includes(u.hostname);
    return u.protocol === "https:" || (u.protocol === "http:" && (u.hostname.endsWith(".onion") || local));
  } catch {
    return false;
  }
}

/**
 * RelayServices lists the relay services quantum-safe payments go through
 * when an account's own fee reserve can't send them (PQ-ACCOUNT-SPEC.md
 * §8.5), tried in order. A relay service is trusted with nothing: it can
 * delay a payment, never change it or take more than it signed.
 */
export function RelayServices() {
  const t = useT();
  const [cfg, setCfg] = useState<GUIConfig | null>(null);
  const [adding, setAdding] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    api.getConfig().then(setCfg, (e) => setError(walletError(e, t)));
  }, [t]);

  const save = async (list: string[]) => {
    if (!cfg) return;
    setBusy(true);
    setError(null);
    try {
      const next = { ...cfg, pqRelayers: list };
      await api.updateConfig(next);
      setCfg(next);
      setAdding("");
    } catch (e) {
      setError(walletError(e, t));
    } finally {
      setBusy(false);
    }
  };

  const list = cfg?.pqRelayers ?? [];
  const valid = relayURL(adding);
  return (
    <div className="flex flex-col gap-2">
      <h2 className="text-lg font-semibold">{t("pq.relays.title")}</h2>
      <p className="max-w-xl text-sm text-muted-foreground">{t("pq.relays.desc")}</p>
      <Panel className="flex flex-col divide-y divide-border">
        {list.length === 0 && <p className="px-4 py-3 text-sm text-muted-foreground">{t("pq.relays.none")}</p>}
        {list.map((r) => (
          <div key={r} className="flex items-center gap-3 px-4 py-2.5">
            <span className="min-w-0 flex-1 truncate font-mono text-sm">{r}</span>
            <button
              type="button"
              className="btn btn-flat"
              disabled={busy}
              onClick={() => save(list.filter((x) => x !== r))}
              aria-label={t("pq.relays.remove", { url: r })}
            >
              <X className="size-3.5" />
            </button>
          </div>
        ))}
      </Panel>
      <form
        className="flex flex-wrap items-center gap-2"
        onSubmit={(e) => {
          e.preventDefault();
          if (valid && !list.includes(adding.trim())) save([...list, adding.trim()]);
        }}
      >
        <input
          className="input min-w-0 flex-1 font-mono"
          value={adding}
          onChange={(e) => setAdding(e.target.value)}
          placeholder="https://"
          aria-label={t("pq.relays.address")}
          spellCheck={false}
        />
        <button type="submit" className="btn btn-secondary" disabled={busy || !valid}>
          {busy ? <Loader2 className="size-3.5 animate-spin" /> : <Plus className="size-3.5" />}
          {t("pq.relays.add")}
        </button>
      </form>
      {adding && !valid && <p className="text-sm text-critical-ink">{t("pq.relays.invalid")}</p>}
      {error && <Notice tone="critical">{error}</Notice>}
    </div>
  );
}
