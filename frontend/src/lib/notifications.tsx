import { createContext, ReactNode, useCallback, useContext, useEffect, useMemo, useRef, useState } from "react";
import { api, type KeptNotice } from "./api";
import { useWallet } from "./wallet";

/** What a notification is about, for its icon. */
export type NoticeKind = "synced" | "lowdisk" | "received" | "sent" | "failed" | "request";

export type AppNotice = {
  id: number;
  kind: NoticeKind;
  title: string;
  body: string;
  at: number;
  read: boolean;
  /** Where in the app it's about, opened as it's clicked: a transaction on the History page. */
  link?: string;
};

type Ctx = {
  notices: AppNotice[];
  unread: number;
  push: (kind: NoticeKind, title: string, body: string, link?: string) => void;
  markRead: () => void;
  clear: () => void;
};

const NoticeContext = createContext<Ctx>({
  notices: [],
  unread: 0,
  push: () => {},
  markRead: () => {},
  clear: () => {},
});

/** How many notifications are kept; the oldest go first. */
const KEEP = 50;
let nextId = 1;

/**
 * NEEDS_YOU are the kinds that ask something of the user: kept across
 * restarts, sealed with the wallet, where the others last as long as the
 * app runs.
 */
const NEEDS_YOU: ReadonlySet<NoticeKind> = new Set<NoticeKind>(["lowdisk", "failed"]);
const KINDS: ReadonlySet<string> = new Set(["synced", "lowdisk", "received", "sent", "failed", "request"]);

const sameNotice = (a: { kind: string; at: number; title: string }, b: { kind: string; at: number; title: string }) =>
  a.kind === b.kind && a.at === b.at && a.title === b.title;

/** merge adds the kept notices not already shown, newest first. */
function merge(shown: AppNotice[], kept: KeptNotice[]): AppNotice[] {
  const added = kept
    .filter((k) => KINDS.has(k.kind) && !shown.some((s) => sameNotice(s, k)))
    .map((k) => ({ ...k, kind: k.kind as NoticeKind, id: nextId++ }));
  return [...shown, ...added].sort((a, b) => b.at - a.at).slice(0, KEEP);
}

/**
 * NotificationsProvider keeps what the app has had to tell the user, newest
 * first, for the top bar's notifications. Those that need the user are
 * also kept by the backend, sealed (B11): read back as the wallet unlocks,
 * and saved again as they change while it's unlocked.
 */
export function NotificationsProvider({ children }: { children: ReactNode }) {
  const [notices, setNotices] = useState<AppNotice[]>([]);
  const { info } = useWallet();
  const open = !!info && !info.locked && info.hasPassword;
  // Whether the kept ones were read since the wallet last unlocked: until
  // then, saving would drop them
  const [loaded, setLoaded] = useState(false);
  const saved = useRef("");

  useEffect(() => {
    if (!open) {
      setLoaded(false);
      return;
    }
    let alive = true;
    api
      .walletNotices()
      .then((kept) => {
        if (!alive) return;
        setNotices((n) => merge(n, kept));
        saved.current = JSON.stringify(kept);
        setLoaded(true);
      })
      .catch(() => {});
    return () => {
      alive = false;
    };
  }, [open]);

  useEffect(() => {
    if (!open || !loaded) return;
    const keep: KeptNotice[] = notices
      .filter((n) => NEEDS_YOU.has(n.kind))
      .map(({ kind, title, body, link, at, read }) => ({ kind, title, body, link, at, read }));
    const json = JSON.stringify(keep);
    if (json === saved.current) return;
    saved.current = json;
    api.walletSaveNotices(keep).catch(() => {
      saved.current = "";
    });
  }, [notices, open, loaded]);

  const push = useCallback((kind: NoticeKind, title: string, body: string, link?: string) => {
    setNotices((n) => [{ id: nextId++, kind, title, body, at: Date.now(), read: false, link }, ...n].slice(0, KEEP));
  }, []);
  const markRead = useCallback(
    () => setNotices((n) => (n.some((x) => !x.read) ? n.map((x) => ({ ...x, read: true })) : n)),
    [],
  );
  const clear = useCallback(() => setNotices([]), []);
  const value = useMemo(
    () => ({ notices, unread: notices.filter((n) => !n.read).length, push, markRead, clear }),
    [notices, push, markRead, clear],
  );
  return <NoticeContext.Provider value={value}>{children}</NoticeContext.Provider>;
}

export const useNotifications = () => useContext(NoticeContext);
