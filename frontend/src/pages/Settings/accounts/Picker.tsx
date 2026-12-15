import { useEffect, useState, type ReactNode } from "react";
import { motion } from "motion/react";
import { ChevronDown, Loader2 } from "lucide-react";
import { SeedCandidate, SeedScheme } from "../../../lib/api";
import { formatBalance, formatInt, shortHex } from "../../../lib/format";
import { useNode } from "../../../lib/live";
import { STAGGER, useStagger } from "../../../lib/motion";
import { useT } from "../../../i18n";
import { Notice } from "../../../components/ui/bits";
import { Panel, Row, Rows } from "../../../components/ui/Panel";
import { TechnicalDetails } from "../../../components/ui/TechnicalDetails";
import { Pill } from "../../../components/ui/Pill";
import { Segmented } from "../../../components/ui/Segmented";
import { AddressAvatar } from "../../../components/ui/AddressAvatar";
import { GroupedAddress } from "../../../components/ui/AccountParts";
import { useRescanUnread } from "../../Wallet/accountActions";
import { type Found, pickKey } from "../../Wallet/PhraseImport";
import { Group } from "../fields";

/** How many accounts a scan shows at a time. */
export const BATCH = 5;
const SCHEMES: SeedScheme[] = ["standard", "ledgerlive", "legacy"];

/**
 * PhrasePicker lists the accounts a recovery phrase holds to pick from, as
 * two Settings groups: the path to look along, as a setting, then the
 * accounts found there with what each holds (those used picked by the
 * scans, those in the wallet ticked off), more loading on demand, and
 * below them any others the phrase holds (extra). A path's
 * first batch loads when it is first shown, and scans read while the node
 * couldn't are read again once it can. onScan reports its own errors.
 */
export function PhrasePicker({
  found,
  picked,
  onToggle,
  onScan,
  error,
  aside,
  extra,
  pathDesc,
  initialScheme = "standard",
}: {
  found: Found;
  picked: Set<string>;
  onToggle: (c: SeedCandidate) => void;
  onScan: (scheme: SeedScheme, from: number) => Promise<void>;
  error?: string | null;
  /** What acts on the picks, across from the accounts' title. */
  aside?: ReactNode;
  /** More of the phrase's accounts to pick, below those along the path (QuantumSafeFound). */
  extra?: ReactNode;
  /** What the paths are, where they aren't a phrase's. */
  pathDesc?: string;
  /** The path shown first. */
  initialScheme?: SeedScheme;
}) {
  const t = useT();
  const node = useNode();
  const stagger = useStagger();
  const [scheme, setScheme] = useState<SeedScheme>(initialScheme);
  const [loading, setLoading] = useState(false);
  // Paths show only with the technical details open
  const [technical, setTechnical] = useState(false);
  const load = async (s: SeedScheme, from: number) => {
    setLoading(true);
    await onScan(s, from);
    setLoading(false);
  };
  useRescanUnread(found, onScan, BATCH);

  useEffect(() => {
    if (found[scheme].length === 0) load(scheme, 0);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [scheme]);

  const list = found[scheme];
  const unread = (node && !node.running) || list.some((c) => c.balanceWei === "");

  return (
    <>
      <Group title={t("wallet.find.pathGroup")} desc={pathDesc ?? t("wallet.find.pathDesc")}>
        <Rows>
          <Row title={t("wallet.find.path")} desc={t(`wallet.import.schemeWallets.${scheme}`)}>
            <Segmented<SeedScheme>
              options={SCHEMES.map((s) => ({ value: s, label: t(`wallet.import.scheme.${s}`) }))}
              value={scheme}
              onChange={setScheme}
            />
          </Row>
        </Rows>
        <TechnicalDetails open={technical} onToggle={setTechnical}>
          <p className="font-mono text-sm text-muted-foreground">{t(`wallet.import.schemePath.${scheme}`)}</p>
        </TechnicalDetails>
      </Group>

      <Group title={t("wallet.find.accountsGroup")} desc={t("wallet.find.accountsDesc")} aside={aside}>
        {unread && <Notice tone="info">{t("wallet.import.noBalances")}</Notice>}
        <Panel className="overflow-hidden">
          <motion.ul key={scheme} {...stagger} className="divide-y divide-border">
            {list.map((c) => (
              <motion.li key={`${c.scheme}/${c.index}`} variants={STAGGER.item}>
                <FoundRow c={c} picked={picked.has(pickKey(c))} onToggle={() => onToggle(c)} showPath={technical} />
              </motion.li>
            ))}
            {list.length === 0 && loading && (
              <li className="flex h-16 items-center justify-center text-muted-foreground">
                <Loader2 className="size-4 animate-spin" />
              </li>
            )}
          </motion.ul>
          {list.length > 0 && (
            <button
              type="button"
              disabled={loading}
              onClick={() => load(scheme, list.length)}
              className="flex h-12 w-full items-center justify-center gap-1.5 border-t border-border text-sm font-medium text-brand transition-colors enabled:hover:bg-hover disabled:opacity-60"
            >
              {loading ? <Loader2 className="size-3.5 animate-spin" /> : <ChevronDown className="size-3.5" />}
              {t("wallet.import.more")}
            </button>
          )}
        </Panel>
        {extra}
        {error && <Notice tone="critical">{error}</Notice>}
      </Group>
    </>
  );
}

/**
 * FoundRow is one account the phrase holds along a path, as PickRow draws
 * it: where under the phrase it is, whether it was used, and whether it's
 * in the wallet or kept for a quantum-safe account's leg.
 */
function FoundRow({
  c,
  picked,
  onToggle,
  showPath,
}: {
  c: SeedCandidate;
  picked: boolean;
  onToggle: () => void;
  showPath: boolean;
}) {
  const t = useT();
  return (
    <PickRow
      address={c.address}
      balanceWei={c.balanceWei}
      picked={picked}
      onToggle={onToggle}
      inWallet={c.inWallet}
      locked={c.reserved}
      label={
        showPath ? (
          <span className="truncate font-mono">{c.path}</span>
        ) : (
          <span className="truncate">{t("wallet.find.account", { n: formatInt(c.index + 1) })}</span>
        )
      }
      pills={
        <>
          {c.used && <Pill tone="brand">{t("wallet.import.used")}</Pill>}
          {c.inWallet && <Pill>{t("wallet.import.inWallet")}</Pill>}
          {c.reserved && !c.inWallet && <Pill>{t("wallet.import.reserved")}</Pill>}
        </>
      }
    />
  );
}

/**
 * PickRow is one account a phrase holds, to pick, as the Accounts list
 * draws one: picked or not, its whole address grouped as a card number is
 * (shortened where the row has no room), what it is under the address,
 * and what it holds ("" when the node can't tell). One in the wallet is
 * ticked off, one locked can't be picked.
 */
export function PickRow({
  address,
  balanceWei,
  picked,
  onToggle,
  inWallet = false,
  locked = false,
  label,
  pills,
}: {
  address: string;
  balanceWei: string;
  picked: boolean;
  onToggle: () => void;
  inWallet?: boolean;
  locked?: boolean;
  label: ReactNode;
  pills?: ReactNode;
}) {
  const off = inWallet || locked;
  return (
    <label
      className={`flex items-center gap-3.5 px-4 py-3 transition-colors ${off ? "" : "cursor-pointer hover:bg-hover"} ${
        picked && !locked ? "bg-brand-muted/40" : ""
      }`}
    >
      <input
        type="checkbox"
        className="size-4 shrink-0 cursor-pointer accent-[var(--brand-fill)] disabled:cursor-default"
        checked={(picked && !locked) || inWallet}
        disabled={off}
        onChange={onToggle}
      />
      <AddressAvatar address={address} size={36} className={off ? "opacity-50" : ""} />
      <span className={`@container flex min-w-0 flex-1 flex-col gap-0.5 ${off ? "opacity-60" : ""}`}>
        <span className="hidden truncate @md:block">
          <GroupedAddress address={address} />
        </span>
        <span className="font-mono @md:hidden">{shortHex(address, 10, 8)}</span>
        <span className="flex min-w-0 items-center gap-2 text-sm text-muted-foreground">
          {label}
          {pills}
        </span>
      </span>
      <span className="shrink-0 text-right tabular-nums">
        {balanceWei !== "" ? (
          <>
            {formatBalance(balanceWei, 6)} <span className="text-muted-foreground">LAX</span>
          </>
        ) : (
          <span className="text-muted-foreground">—</span>
        )}
      </span>
    </label>
  );
}
