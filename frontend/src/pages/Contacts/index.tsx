import { useEffect, useId, useMemo, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { AnimatePresence, motion } from "motion/react";
import {
  ArrowUpRight,
  BookUser,
  ChevronDown,
  ChevronRight,
  Download,
  HandCoins,
  Pencil,
  Plus,
  Search,
  Star,
  Trash2,
  Upload,
} from "lucide-react";
import { api, Contact, ContactsImport, exportContacts, walletError } from "../../lib/api";
import { formatLax, shortHex } from "../../lib/format";
import { useNode } from "../../lib/live";
import { useFinalDepth } from "../../lib/finality";
import { useContacts } from "../../lib/contacts";
import { useOfflineMode } from "../../lib/offline";
import { useWallet } from "../../lib/wallet";
import { FADE_OUT, GLIDE, SPRING, STAGGER, useStagger } from "../../lib/motion";
import { ToolbarAccessory } from "../../lib/toolbar";
import { useNow } from "../../lib/useNow";
import { PAGE_WIDE } from "../../lib/layout";
import { useAgo, useLang, useT } from "../../i18n";
import { Fact, Facts, Panel } from "../../components/ui/Panel";
import { CopyButton, EmptySymbol, Notice } from "../../components/ui/bits";
import { Tooltip } from "../../components/ui/Tooltip";
import { AddressAvatar } from "../../components/ui/AddressAvatar";
import { GroupedAddress } from "../../components/ui/AccountParts";
import { GlowCard } from "../../components/ui/GlowCard";
import { SearchField } from "../../components/ui/SearchField";
import { Drawer } from "../../components/ui/Drawer";
import { ActivitySpinner } from "../../components/ui/ActivitySpinner";
import { StatusTile, StatusWord } from "../../components/ui/StatusTile";
import { activityLook, toActivity, type Activity } from "../Wallet/Activity";
import { ContactModal, RemoveContactModal } from "./ContactForm";

/** The largest file the contacts import takes, as the backend takes it. */
const MAX_IMPORT_BYTES = 2 * 1024 * 1024;

/** The most favourites shown as tiles; the rest are in the list, starred. */
const MAX_TILES = 8;

/**
 * ContactsPage is the contacts page, in the Payments page's design: the
 * people and services the user sends to, by name. Favourites sit on top as
 * people to tap, a click from sending; below, every contact by the letter
 * its name starts with, as a phone's contacts, a row's hover offering Send
 * and Request. A contact opens in the inspector: its address whole, Send,
 * Request and Copy, when it was last sent to and added, its note, the
 * payments between the account and it, and Edit and Remove. The contacts
 * can be searched, added, and imported or exported as JSON or CSV.
 */
export default function ContactsPage() {
  const t = useT();
  const stagger = useStagger();
  const navigate = useNavigate();
  const offline = useOfflineMode();
  const { account } = useWallet();
  const { contacts, setFavorite, importBook } = useContacts();
  const { lang } = useLang();
  const [query, setQuery] = useState("");
  const [opened, setOpened] = useState<string | null>(null);
  const [editing, setEditing] = useState<Contact | null | "new">(null);
  const [removing, setRemoving] = useState<Contact | null>(null);
  const [imported, setImported] = useState<ContactsImport | null>(null);
  const [message, setMessage] = useState<{ tone: "info" | "critical"; text: string } | null>(null);
  const fileInput = useRef<HTMLInputElement>(null);

  const q = query.trim().toLowerCase();
  const shown = useMemo(() => {
    if (!contacts || !q) return contacts ?? [];
    return contacts.filter(
      (c) =>
        c.name.toLowerCase().includes(q) || c.address.toLowerCase().includes(q) || c.note.toLowerCase().includes(q),
    );
  }, [contacts, q]);
  const favorites = useMemo(() => (contacts ?? []).filter((c) => c.favorite), [contacts]);
  // By the letter each name starts with, as a phone's contacts: anything else under #
  const groups = useMemo(() => {
    const sorted = [...shown].sort((x, y) => x.name.localeCompare(y.name, lang, { sensitivity: "base" }));
    const out: { letter: string; contacts: Contact[] }[] = [];
    for (const c of sorted) {
      const first = c.name.trim().charAt(0).toLocaleUpperCase(lang);
      const letter = /\p{L}/u.test(first) ? first : "#";
      const last = out[out.length - 1];
      if (last?.letter === letter) last.contacts.push(c);
      else out.push({ letter, contacts: [c] });
    }
    return out;
  }, [shown, lang]);

  const say = (tone: "info" | "critical", text: string) => {
    setImported(null);
    setMessage({ tone, text });
  };

  const readImport = async (f: File | undefined) => {
    if (fileInput.current) fileInput.current.value = "";
    if (!f) return;
    if (f.size > MAX_IMPORT_BYTES) return say("critical", t("contacts.err.file"));
    try {
      const res = await importBook(await f.text());
      setMessage(null);
      setImported(res);
    } catch (e) {
      say("critical", walletError(e, t));
    }
  };

  const doExport = async (format: "json" | "csv") => {
    try {
      const data = await api.contactsExport(format);
      if (await exportContacts(format, data)) say("info", t("contacts.exported", { n: contacts?.length ?? 0 }));
    } catch (e) {
      say("critical", walletError(e, t));
    }
  };

  const send = (c: Contact) => navigate(`/send?to=${c.address}`);
  // Asking them for an amount: the Payments page's sheet, them filled in as who's asked
  const canRequest = !offline && !!account;
  const request = (c: Contact) => navigate(`/payments?${new URLSearchParams({ new: "1", payer: c.address })}`);
  const star = (c: Contact) => setFavorite(c.id, !c.favorite).catch((e) => say("critical", walletError(e, t)));

  if (!contacts) return null;
  const empty = contacts.length === 0;
  const inspected = contacts.find((c) => c.id === opened) ?? null;

  return (
    <div className={`flex flex-col gap-6 p-5 ${PAGE_WIDE}`}>
      <ToolbarAccessory>
        <div className="flex items-center gap-2">
          <ContactsActions canExport={!empty} onImport={() => fileInput.current?.click()} onExport={doExport} />
          <motion.button
            type="button"
            onClick={() => setEditing("new")}
            whileTap={{ scale: 0.96 }}
            className="no-drag btn btn-primary btn-sm px-3.5 font-semibold"
          >
            <Plus className="size-4" strokeWidth={2.5} />
            {t("contacts.add.title")}
          </motion.button>
        </div>
      </ToolbarAccessory>
      <input
        ref={fileInput}
        type="file"
        accept=".json,.csv,application/json,text/csv"
        className="sr-only"
        tabIndex={-1}
        aria-hidden
        onChange={(e) => readImport(e.target.files?.[0])}
      />

      {imported && <ImportResult result={imported} onClose={() => setImported(null)} />}
      {message && (
        <Notice
          tone={message.tone}
          action={
            <button type="button" className="btn btn-tinted btn-sm" onClick={() => setMessage(null)}>
              {t("common.close")}
            </button>
          }
        >
          {message.text}
        </Notice>
      )}

      {empty ? (
        // No contacts yet: what it is for, and the two ways to fill it
        <GlowCard {...stagger} className="px-6 py-14" wash>
          <div className="flex flex-col items-center gap-5 text-center">
            <motion.div variants={STAGGER.item}>
              <EmptySymbol icon={BookUser} className="size-12 text-brand" />
            </motion.div>
            <motion.div variants={STAGGER.item} className="flex max-w-md flex-col gap-1.5">
              <h2 className="text-2xl font-semibold tracking-tight">{t("contacts.empty.title")}</h2>
              <p className="text-muted-foreground">{t("contacts.empty.desc")}</p>
            </motion.div>
            <motion.div variants={STAGGER.item} className="flex flex-wrap justify-center gap-3">
              <button
                type="button"
                className="btn btn-primary btn-lg min-w-40 rounded-full px-5"
                onClick={() => setEditing("new")}
              >
                <Plus className="size-4" />
                {t("contacts.add.title")}
              </button>
              <button
                type="button"
                className="btn btn-flat btn-lg min-w-40 rounded-full px-5"
                onClick={() => fileInput.current?.click()}
              >
                <Download className="size-4" />
                {t("contacts.import")}
              </button>
            </motion.div>
          </div>
        </GlowCard>
      ) : (
        <>
          <SearchField
            placeholder={t("contacts.search")}
            aria-label={t("contacts.search")}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={(e) => e.key === "Escape" && setQuery("")}
            onClear={() => setQuery("")}
            clearLabel={t("contacts.search.clear")}
          />

          {/* The favourites, people to tap, a click from sending; out of the way while searching */}
          <AnimatePresence initial={false}>
            {!q && favorites.length > 0 && (
              <motion.div
                key="favorites"
                initial={{ height: 0, opacity: 0 }}
                animate={{ height: "auto", opacity: 1 }}
                exit={{ height: 0, opacity: 0 }}
                transition={SPRING}
                className="-mx-2 -my-2 overflow-hidden px-2 py-2"
              >
                <section className="flex flex-col gap-2">
                  <h3 className="px-1 text-xs font-semibold tracking-wider text-muted-foreground">
                    {t("contacts.favorites")}
                  </h3>
                  <motion.ul {...stagger} className="-mx-1 flex gap-4 overflow-x-auto px-1 pt-1 pb-1">
                    <AnimatePresence initial={false} mode="popLayout">
                      {favorites.slice(0, MAX_TILES).map((c) => (
                        <FavoritePerson key={c.id} contact={c} onSend={() => send(c)} />
                      ))}
                    </AnimatePresence>
                  </motion.ul>
                </section>
              </motion.div>
            )}
          </AnimatePresence>

          {q && (
            <p className="-mb-3 px-1 text-sm text-muted-foreground">
              {t("contacts.countOf", { n: shown.length, total: contacts.length })}
            </p>
          )}
          {shown.length === 0 ? (
            <div className="flex flex-col items-center gap-3 py-14 text-center text-muted-foreground">
              <EmptySymbol icon={Search} />
              <p>{t("contacts.noMatch", { query: query.trim() })}</p>
            </div>
          ) : (
            groups.map((g) => (
              <section key={g.letter} className="flex flex-col gap-2">
                <h3 className="px-1 text-xs font-semibold tracking-wider text-muted-foreground">{g.letter}</h3>
                <Panel className="overflow-hidden">
                  <motion.ul {...stagger} className="flex flex-col divide-y divide-border">
                    <AnimatePresence initial={false} mode="popLayout">
                      {g.contacts.map((c) => (
                        <ContactRow
                          key={c.id}
                          contact={c}
                          opened={opened === c.id}
                          onOpen={() => setOpened(c.id)}
                          onSend={() => send(c)}
                          onRequest={canRequest ? () => request(c) : undefined}
                        />
                      ))}
                    </AnimatePresence>
                  </motion.ul>
                </Panel>
              </section>
            ))
          )}
        </>
      )}

      <Drawer
        open={!!inspected}
        onClose={() => setOpened(null)}
        width="max-w-md"
        title={inspected?.name ?? ""}
        meta={inspected?.favorite ? t("contacts.favorite") : undefined}
      >
        {inspected && (
          <ContactInspector
            contact={inspected}
            onSend={() => send(inspected)}
            onRequest={canRequest ? () => request(inspected) : undefined}
            onFavorite={() => star(inspected)}
            onEdit={() => setEditing(inspected)}
            onRemove={() => setRemoving(inspected)}
          />
        )}
      </Drawer>

      <ContactModal
        open={editing !== null}
        contact={editing === "new" ? null : editing}
        onClose={() => setEditing(null)}
      />
      <RemoveContactModal contact={removing} onClose={() => setRemoving(null)} />
    </div>
  );
}

/**
 * FavoritePerson is a favourite on top of the page, as a person to tap on
 * a phone's share sheet: its avatar, large, and its name; a click sends to
 * it, the send arrow showing on the avatar's corner under the pointer.
 */
function FavoritePerson({ contact: c, onSend }: { contact: Contact; onSend: () => void }) {
  const t = useT();
  return (
    <motion.li
      layout
      variants={STAGGER.item}
      exit={{ opacity: 0, scale: 0.9, transition: FADE_OUT }}
      className="shrink-0"
    >
      <Tooltip content={t("contacts.sendTo", { name: c.name })}>
        <motion.button
          type="button"
          onClick={onSend}
          whileHover={{ y: -2 }}
          whileTap={{ scale: 0.95 }}
          transition={GLIDE}
          className="group flex w-[4.5rem] flex-col items-center gap-1.5 text-center"
          aria-label={t("contacts.sendTo", { name: c.name })}
        >
          <span className="relative">
            <AddressAvatar address={c.address} size={56} />
            <span className="absolute -right-0.5 -bottom-0.5 grid size-5 scale-50 place-items-center rounded-full bg-brand text-brand-foreground opacity-0 ring-2 ring-background transition-[opacity,scale] duration-200 group-hover:scale-100 group-hover:opacity-100 group-focus-visible:scale-100 group-focus-visible:opacity-100">
              <ArrowUpRight className="size-3" strokeWidth={2.75} />
            </span>
          </span>
          <span className="w-full truncate text-xs font-medium">{c.name}</span>
        </motion.button>
      </Tooltip>
    </motion.li>
  );
}

/**
 * ContactRow is one contact of the list: who, at which address, the note's
 * first line, and when last sent to. The whole row opens it in the
 * inspector; hovered (or a control in it focused), when it was last sent to
 * gives way to Send and Request, as the Payments page's rows do.
 */
function ContactRow({
  contact: c,
  opened,
  onOpen,
  onSend,
  onRequest,
}: {
  contact: Contact;
  opened: boolean;
  onOpen: () => void;
  onSend: () => void;
  onRequest?: () => void;
}) {
  const t = useT();
  const ago = useAgo();
  const now = useNow(60_000);
  const label = useId();
  return (
    <motion.li
      layout="position"
      variants={STAGGER.item}
      exit={{ opacity: 0, transition: FADE_OUT }}
      transition={SPRING}
    >
      <div className="group relative flex h-16 items-center gap-3.5 px-4">
        <button
          type="button"
          onClick={onOpen}
          aria-haspopup="dialog"
          aria-expanded={opened}
          aria-labelledby={label}
          className={`absolute inset-0 transition-colors group-hover:bg-hover focus-visible:-outline-offset-2 ${opened ? "bg-hover" : ""}`}
        />
        <span className="pointer-events-none relative">
          <AddressAvatar address={c.address} size={40} />
        </span>
        <div id={label} className="pointer-events-none relative min-w-0 flex-1">
          <div className="flex items-center gap-1.5 font-medium">
            <span className="truncate">{c.name}</span>
            <AnimatePresence initial={false}>
              {c.favorite && (
                <motion.span
                  initial={{ opacity: 0, scale: 0.4 }}
                  animate={{ opacity: 1, scale: 1 }}
                  exit={{ opacity: 0, scale: 0.4, transition: FADE_OUT }}
                  transition={GLIDE}
                  className="flex shrink-0"
                >
                  <Star className="size-3.5 fill-current text-warn" aria-label={t("contacts.favorite")} />
                </motion.span>
              )}
            </AnimatePresence>
          </div>
          <div className="flex min-w-0 items-center gap-1.5 text-sm text-muted-foreground">
            <span className="shrink-0 font-mono">{shortHex(c.address, 6, 4)}</span>
            {c.note && <span className="truncate">· {c.note.split("\n")[0]}</span>}
          </div>
        </div>
        {/* When last sent to, and in its place on hover what's done with them */}
        <div className="grid shrink-0 items-center justify-items-end [&>*]:col-start-1 [&>*]:row-start-1">
          <span className="pointer-events-none relative hidden text-sm text-muted-foreground transition-[opacity,translate] duration-200 ease-[cubic-bezier(0.2,0.8,0.2,1)] group-focus-within:-translate-y-1 group-focus-within:opacity-0 group-hover:-translate-y-1 group-hover:opacity-0 md:inline">
            {c.lastSentAt > 0 ? t("contacts.lastSent", { when: ago(c.lastSentAt, now) }) : ""}
          </span>
          <div className="pointer-events-none relative flex translate-y-1 items-center gap-1.5 opacity-0 transition-[opacity,translate] duration-250 ease-[cubic-bezier(0.2,0.8,0.2,1)] group-focus-within:pointer-events-auto group-focus-within:translate-y-0 group-focus-within:opacity-100 group-focus-within:delay-50 group-hover:pointer-events-auto group-hover:translate-y-0 group-hover:opacity-100 group-hover:delay-50">
            <button type="button" className="btn btn-primary btn-sm rounded-full" onClick={onSend}>
              <ArrowUpRight className="size-3.5" />
              {t("nav.send")}
            </button>
            {onRequest && (
              <button type="button" className="btn btn-flat btn-sm rounded-full" onClick={onRequest}>
                <HandCoins className="size-3.5" />
                {t("wallet.request")}
              </button>
            )}
          </div>
        </div>
      </div>
    </motion.li>
  );
}

/** How many of the payments with a contact its inspector shows. */
const WITH_RECENT = 5;

/**
 * ContactInspector is a contact in the inspector: its avatar, large, and
 * its whole address grouped to check against what the other party gave;
 * Send, Request, Copy and the favourite's star; when it was last sent to
 * and added; its note; the selected account's latest payments with it
 * (each opening in the History), and Edit and Remove.
 */
function ContactInspector({
  contact: c,
  onSend,
  onRequest,
  onFavorite,
  onEdit,
  onRemove,
}: {
  contact: Contact;
  onSend: () => void;
  onRequest?: () => void;
  onFavorite: () => void;
  onEdit: () => void;
  onRemove: () => void;
}) {
  const t = useT();
  const ago = useAgo();
  const now = useNow(60_000);
  const { lang } = useLang();
  const date = (s: number) => new Date(s * 1000).toLocaleDateString(lang, { dateStyle: "medium" });
  return (
    <div className="flex flex-col gap-5 px-5 pt-1 pb-5">
      <div className="flex flex-col items-center gap-3 text-center">
        <AddressAvatar address={c.address} size={72} />
        <GroupedAddress address={c.address} lines={2} className="text-sm leading-relaxed" />
        <div className="flex flex-wrap justify-center gap-2">
          <button type="button" className="btn btn-primary btn-sm rounded-full px-3.5" onClick={onSend}>
            <ArrowUpRight className="size-3.5" />
            {t("nav.send")}
          </button>
          {onRequest && (
            <button type="button" className="btn btn-flat btn-sm rounded-full px-3.5" onClick={onRequest}>
              <HandCoins className="size-3.5" />
              {t("wallet.request")}
            </button>
          )}
          <Tooltip content={t("common.copy")}>
            <span className="flex">
              <CopyButton value={c.address} className="btn-flat rounded-full" />
            </span>
          </Tooltip>
          <Tooltip content={c.favorite ? t("contacts.unfavorite") : t("contacts.favorite")}>
            <button
              type="button"
              className={`btn btn-flat btn-sm btn-icon rounded-full ${c.favorite ? "text-warn-ink" : ""}`}
              onClick={onFavorite}
              aria-pressed={c.favorite}
              aria-label={c.favorite ? t("contacts.unfavorite") : t("contacts.favorite")}
            >
              <motion.span key={String(c.favorite)} initial={{ scale: 0.5 }} animate={{ scale: 1 }} transition={GLIDE}>
                <Star className={`size-3.5 ${c.favorite ? "fill-current" : ""}`} />
              </motion.span>
            </button>
          </Tooltip>
        </div>
      </div>

      <Facts>
        <Fact label={t("contacts.lastSentLabel")}>
          {c.lastSentAt > 0 ? (
            <Tooltip content={new Date(c.lastSentAt * 1000).toLocaleString(lang)}>
              <span>{ago(c.lastSentAt, now)}</span>
            </Tooltip>
          ) : (
            t("contacts.neverSent")
          )}
        </Fact>
        <Fact label={t("contacts.added")}>{date(c.createdAt)}</Fact>
      </Facts>
      {c.note && (
        <div className="flex flex-col gap-1 rounded-lg bg-muted/60 px-3 py-2.5 text-sm">
          <span>{t("contacts.note")}</span>
          <p className="selectable break-words whitespace-pre-wrap text-muted-foreground">{c.note}</p>
        </div>
      )}

      <PaymentsWith address={c.address} now={now} />

      <div className="flex justify-center gap-2">
        <button type="button" className="btn btn-flat btn-sm rounded-full px-3.5" onClick={onEdit}>
          <Pencil className="size-3.5" />
          {t("contacts.edit.title")}
        </button>
        <button type="button" className="btn btn-flat btn-sm rounded-full px-3.5 text-critical-ink" onClick={onRemove}>
          <Trash2 className="size-3.5" />
          {t("contacts.remove.cta")}
        </button>
      </div>
    </div>
  );
}

/**
 * PaymentsWith is the selected account's latest payments with an address,
 * as History's rows show them, small: each its status tile, its state's
 * word and when, and the amount; each opens it in the History, and See all
 * the History of them all. Nothing on an offline signer or without an
 * account, and only its heading while there are none.
 */
function PaymentsWith({ address, now }: { address: string; now: number }) {
  const t = useT();
  const ago = useAgo();
  const navigate = useNavigate();
  const offline = useOfflineMode();
  const node = useNode();
  const depth = useFinalDepth();
  const { account } = useWallet();
  const head = node?.currentBlock ?? 0;
  const running = !!node?.running;
  const [rows, setRows] = useState<Activity[] | null>(null);
  useEffect(() => {
    setRows(null);
    if (offline || !account || !running) return;
    let alive = true;
    api.walletHistory({ address: account.address, cursor: "", filter: "", with: address, atBlock: 0 }).then(
      (p) => alive && setRows(p.transactions.slice(0, WITH_RECENT).map((tx) => toActivity(tx, account.address, false))),
      () => alive && setRows([]),
    );
    return () => {
      alive = false;
    };
  }, [address, account, offline, running]);
  if (offline || !account || !running) return null;
  const history = `/history?${new URLSearchParams({ with: address })}`;
  return (
    <section className="flex flex-col gap-2">
      <div className="flex items-center justify-between px-1">
        <h3 className="text-xs font-semibold tracking-wider text-muted-foreground">{t("contacts.recentPayments")}</h3>
        {rows && rows.length > 0 && (
          <button
            type="button"
            className="group inline-flex items-center gap-0.5 text-sm font-medium text-brand"
            onClick={() => navigate(history)}
          >
            {t("wallet.seeAll")}
            <ChevronRight className="size-3 transition-transform duration-200 group-hover:translate-x-0.5" />
          </button>
        )}
      </div>
      {rows === null ? (
        <div className="flex justify-center py-3">
          <ActivitySpinner size={16} />
        </div>
      ) : rows.length === 0 ? (
        <p className="px-1 text-sm text-muted-foreground">{t("contacts.recentNone")}</p>
      ) : (
        <ul className="flex flex-col">
          {rows.map((a) => {
            const look = activityLook(a, head, depth, t);
            return (
              <li key={a.key}>
                <button
                  type="button"
                  onClick={() => navigate(`/history?${new URLSearchParams({ account: account.address, tx: a.hash })}`)}
                  className="flex w-full items-center gap-2.5 rounded-xl px-1 py-1.5 text-left text-sm transition-colors hover:bg-hover"
                >
                  <span className="origin-left scale-[0.8]">
                    <StatusTile status={look.status} ring={look.ring} />
                  </span>
                  <span className="-ml-2 min-w-0 flex-1 truncate text-muted-foreground">
                    <StatusWord status={look.status}>{look.word}</StatusWord>
                    {a.time > 0 && <> · {ago(a.time, now)}</>}
                  </span>
                  <span
                    className={`shrink-0 font-semibold tabular-nums ${a.failed ? "text-muted-foreground line-through" : a.kind === "in" ? "text-good-ink" : ""}`}
                  >
                    {a.failed ? "" : a.kind === "in" ? "+" : a.kind === "out" ? "−" : ""}
                    {a.token ?? (
                      <>
                        {formatLax(a.amountWei, 6)} <span className="font-normal text-muted-foreground">LAX</span>
                      </>
                    )}
                  </span>
                </button>
              </li>
            );
          })}
        </ul>
      )}
    </section>
  );
}

/** ImportResult says what an import did, and why entries were left out. */
function ImportResult({ result: r, onClose }: { result: ContactsImport; onClose: () => void }) {
  const t = useT();
  const parts = [t("contacts.imported.added", { n: r.added })];
  if (r.skipped) parts.push(t("contacts.imported.skipped", { n: r.skipped }));
  if (r.invalid) parts.push(t("contacts.imported.invalid", { n: r.invalid }));
  return (
    <Notice
      tone={r.invalid ? "warn" : "info"}
      title={t("contacts.imported.title")}
      action={
        <button type="button" className="btn btn-tinted btn-sm" onClick={onClose}>
          {t("common.close")}
        </button>
      }
    >
      <span>{parts.join(" · ")}</span>
      {r.errors.length > 0 && (
        <ul className="mt-1.5 list-disc pl-5 text-sm">
          {r.errors.map((e) => (
            <li key={e} className="selectable">
              {t("contacts.imported.line", { detail: e })}
            </li>
          ))}
        </ul>
      )}
    </Notice>
  );
}

/**
 * ContactsActions is what acts on all the contacts, in the toolbar: a glass pill,
 * as a flow's steps are, of Import and Export, Export asking JSON or CSV.
 * With no contacts there is nothing to export, so Export opens out once it has.
 */
function ContactsActions({
  canExport,
  onImport,
  onExport,
}: {
  canExport: boolean;
  onImport: () => void;
  onExport: (format: "json" | "csv") => void;
}) {
  const t = useT();
  const [open, setOpen] = useState(false);
  const box = useRef<HTMLDivElement>(null);

  useEffect(() => {
    if (!open) return;
    const onDown = (e: MouseEvent) => {
      if (!box.current?.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    window.addEventListener("mousedown", onDown);
    window.addEventListener("keydown", onKey);
    return () => {
      window.removeEventListener("mousedown", onDown);
      window.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const pick = (format: "json" | "csv") => () => {
    setOpen(false);
    onExport(format);
  };
  const capsule = (lit = false) =>
    `flex h-7 items-center gap-1.5 rounded-full px-2.5 font-medium transition-colors hover:text-foreground focus-visible:text-foreground ${lit ? "text-foreground" : "text-foreground/70"}`;

  return (
    <div ref={box} className="no-drag relative">
      <div className="glass flex h-9 items-center rounded-full px-1.5">
        <button type="button" className={capsule()} onClick={onImport}>
          <Download className="size-4" />
          {t("contacts.importShort")}
        </button>
        <AnimatePresence initial={false}>
          {canExport && (
            <motion.span
              key="export"
              className="flex items-center overflow-hidden"
              initial={{ width: 0, opacity: 0 }}
              animate={{ width: "auto", opacity: 1 }}
              exit={{ width: 0, opacity: 0 }}
              transition={SPRING}
            >
              <span aria-hidden className="mx-1 h-4 w-px shrink-0 bg-border-strong" />
              <button
                type="button"
                className={`${capsule(open)} whitespace-nowrap`}
                onClick={() => setOpen((o) => !o)}
                aria-haspopup="menu"
                aria-expanded={open}
              >
                <Upload className="size-4" />
                {t("contacts.export")}
                <ChevronDown
                  className={`size-3.5 opacity-70 transition-transform duration-200 ${open ? "rotate-180" : ""}`}
                />
              </button>
            </motion.span>
          )}
        </AnimatePresence>
      </div>
      <AnimatePresence>
        {open && canExport && (
          <motion.div
            role="menu"
            className="menu absolute top-full right-0 z-50 mt-2 flex w-56 flex-col gap-px p-1.5 text-foreground"
            initial={{ opacity: 0, y: -4 }}
            animate={{ opacity: 1, y: 0 }}
            exit={{ opacity: 0, transition: FADE_OUT }}
            transition={GLIDE}
          >
            <button type="button" role="menuitem" className="menu-item min-h-10 gap-2.5 px-2.5" onClick={pick("json")}>
              <Upload className="size-4 text-muted-foreground" />
              {t("contacts.export.json")}
            </button>
            <button type="button" role="menuitem" className="menu-item min-h-10 gap-2.5 px-2.5" onClick={pick("csv")}>
              <Upload className="size-4 text-muted-foreground" />
              {t("contacts.export.csv")}
            </button>
          </motion.div>
        )}
      </AnimatePresence>
    </div>
  );
}
