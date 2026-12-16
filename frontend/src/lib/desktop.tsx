import { useEffect, useRef } from "react";
import { useNavigate } from "react-router-dom";
import { api, onEvent, type BackgroundEvent, type PayEvent } from "./api";
import { formatInt, formatLax, sameAddress, shortHex } from "./format";
import { useNode } from "./live";
import { useNotifications } from "./notifications";
import { accountLabel, useWallet } from "./wallet";
import { useContacts } from "./contacts";
import { useT } from "../i18n";

/** A sync shorter than this (a new block arriving at the tip) isn't worth a notification. */
const LONG_SYNC_MS = 2 * 60 * 1000;

/** How many mounted components want the window kept out of screen captures. */
let hiding = 0;

/**
 * useHiddenFromCapture keeps the window out of screenshots, recordings and
 * screen shares while on and mounted: for wherever a recovery phrase, a
 * passphrase, a key or a password can be read on screen. macOS and Windows
 * only; Linux has no way to ask it.
 */
export function useHiddenFromCapture(on = true) {
  useEffect(() => {
    if (!on) return;
    if (hiding++ === 0) window.parallax?.protectContent?.(true);
    return () => {
      if (--hiding === 0) window.parallax?.protectContent?.(false);
    };
  }, [on]);
}

/**
 * forgetPasted clears the clipboard if it still holds one of these secrets,
 * once they're imported: a key or a phrase pasted in shouldn't stay there
 * for whatever reads the clipboard next. Only their hashes leave the
 * window's process (desktop/src/preload.ts clearClipboardIf).
 */
export function forgetPasted(...secrets: string[]) {
  void window.parallax?.clearClipboardIf?.(...secrets).catch(() => {});
}

/** notify shows a desktop notification; clicked, it brings the window forward, and runs onClick if given. */
export function notify(title: string, body: string, onClick?: () => void) {
  if (typeof Notification === "undefined" || Notification.permission === "denied") return;
  const n = new Notification(title, { body, silent: false });
  n.onclick = () => {
    window.focus();
    onClick?.();
  };
}

/**
 * DesktopBehaviors carries out the Settings that act outside the window:
 * keeping the computer awake while syncing, and notifying the user when
 * a long sync finishes, the node stops itself to protect its database
 * from a full disk, a wallet account receives LAX, or one of its sends is
 * confirmed or fails. Those always go to the app's own notifications (the
 * top bar's); the desktop ones are what the setting turns on. It renders
 * nothing.
 */
export function DesktopBehaviors({
  notifications,
  preventSleep,
  keepRunning,
}: {
  notifications: boolean;
  preventSleep: boolean;
  keepRunning: boolean;
}) {
  const t = useT();
  const node = useNode();
  const { push } = useNotifications();
  const navigate = useNavigate();
  const go = useRef(navigate);
  go.current = navigate;

  const awake = preventSleep && !!node?.running && node.syncing;
  useEffect(() => {
    window.parallax?.keepAwake?.(awake);
  }, [awake]);
  useEffect(() => () => window.parallax?.keepAwake?.(false), []);

  // Background (tray) mode: the shell hides the window on close instead of quitting
  useEffect(() => {
    window.parallax?.setTray?.({
      keep: keepRunning,
      open: t("tray.open"),
      quit: t("tray.quit"),
      tip: "Parallax Wallet",
    });
  }, [keepRunning, t]);

  // Sync finished: the node was syncing for a while and has caught up
  const syncingSince = useRef<number | null>(null);
  useEffect(() => {
    if (!node?.running) {
      syncingSince.current = null;
      return;
    }
    if (node.syncing) {
      syncingSince.current ??= Date.now();
      return;
    }
    const since = syncingSince.current;
    syncingSince.current = null;
    if (since !== null && Date.now() - since >= LONG_SYNC_MS) {
      const body = t("notify.synced.body", { block: node.currentBlock.toLocaleString() });
      push("synced", t("notify.synced"), body);
      if (notifications) notify(t("notify.synced"), body);
    }
  }, [node?.running, node?.syncing, node?.currentBlock, notifications, t, push]);

  // The free disk space guard stopped the node
  const on = useRef(notifications);
  on.current = notifications;
  useEffect(
    () =>
      onEvent<{ kind: string }>("node", (evt) => {
        if (evt?.kind !== "lowdisk") return;
        push("lowdisk", t("notify.lowDisk"), t("notify.lowDisk.body"));
        if (on.current) notify(t("notify.lowDisk"), t("notify.lowDisk.body"));
      }),
    [t, push],
  );

  // What waits for an unlock while locked, and payments that won't be made:
  // expired, or left out by another version of the payment that went out
  // (backend/pqbackground.go). Locked, the accounts' names can't be read:
  // the notification says "your account"
  useEffect(
    () =>
      onEvent<BackgroundEvent>("pq-background", (e) => {
        const mine = accounts.current;
        const own = mine.find((a) => a.id === e?.account);
        if (e?.kind === "paymentNotMade") {
          const calls = e.calls ?? [];
          if (calls.length === 0) return;
          const total = calls.reduce((s, c) => s + BigInt(c.valueWei), 0n);
          const amount = `${formatLax(total.toString(), 6)} LAX`;
          const first = calls[0].to;
          const ownTo = mine.find((a) => sameAddress(a.address, first));
          let to = ownTo ? accountLabel(ownTo, mine, t) : (contactName.current(first)?.name ?? shortHex(first, 8, 6));
          if (calls.length > 1) to += ` ${t("pq.activity.andMore", { n: formatInt(calls.length - 1) })}`;
          const account = own ? accountLabel(own, mine, t) : t("pq.badge");
          const bodyKey =
            e.reason === "replaced"
              ? "notify.pq.notMade.replaced.body"
              : e.reason === "failed"
                ? "notify.pq.notMade.failed.body"
                : "notify.pq.expired.body";
          const titleKey = e.reason === "failed" ? "notify.pq.failed" : "notify.pq.expired";
          const [title, body] = [t(titleKey, { amount }), t(bodyKey, { account, to })];
          // To the account's Overview, where it's listed with Send again
          const link = own ? `/?${new URLSearchParams({ account: own.id })}` : "/";
          push("failed", title, body, link);
          if (on.current) notify(title, body, () => go.current(link));
          return;
        }
        if (e?.kind !== "unlockToSend") return;
        const [title, body] = [t("notify.pq.unlockToSend"), t("notify.pq.unlockToSend.body")];
        // To the account's history (its address known once unlocked); while locked, the Overview
        const link = own?.address ? `/history?${new URLSearchParams({ account: own.address })}` : "/";
        const kind = "sent";
        push(kind, title, body, link);
        if (on.current) notify(title, body, () => go.current(link));
      }),
    [t, push],
  );

  // The wallet's transactions in each new block, from the block the watch
  // started at: while syncing it waits, so a catch-up isn't announced as news
  const { info } = useWallet();
  const accounts = useRef(info?.accounts ?? []);
  accounts.current = info?.accounts ?? [];
  // The other side by its contact name when it has one
  const { byAddress } = useContacts();
  const contactName = useRef(byAddress);
  contactName.current = byAddress;
  const seen = useRef<number | null>(null);
  const reading = useRef(false);
  const watching = !!node?.running && !node.syncing && !!info?.hasPassword && (info?.accounts.length ?? 0) > 0;
  const head = node?.currentBlock ?? 0;
  useEffect(() => {
    if (!watching) {
      seen.current = null;
      return;
    }
    if (seen.current === null) {
      seen.current = head;
      return;
    }
    if (head <= seen.current || reading.current) return;
    reading.current = true;
    api
      .walletActivitySince(seen.current)
      .then(async ({ transactions, head: readTo, pq }) => {
        seen.current = Math.max(seen.current ?? 0, readTo);
        const mine = accounts.current;
        const find = (a: string) => mine.find((x) => sameAddress(x.address, a));
        for (const tx of transactions) {
          const from = find(tx.from);
          const to = tx.to ? find(tx.to) : undefined;
          const amount = `${formatLax(tx.valueWei, 6)} LAX`;
          const block = formatInt(tx.block);
          let kind: "received" | "sent" | "failed", title: string, body: string;
          if (from) {
            const account = accountLabel(from, mine, t);
            const dest = to
              ? accountLabel(to, mine, t)
              : tx.to
                ? (contactName.current(tx.to)?.name ?? shortHex(tx.to, 8, 6))
                : t("mempool.creation");
            kind = tx.failed ? "failed" : "sent";
            title = t(tx.failed ? "notify.txFailed" : "notify.sent", { amount });
            body = t("notify.sent.body", { account, to: dest, block });
          } else if (to) {
            kind = "received";
            title = t("notify.received", { amount });
            const sender = contactName.current(tx.from)?.name ?? shortHex(tx.from, 8, 6);
            body = t("notify.received.body", { account: accountLabel(to, mine, t), from: sender, block });
          } else continue;
          // Opened, the transaction on the History page, of the account it's about
          const link = `/history?${new URLSearchParams({ account: (from ?? to)!.address, tx: tx.hash })}`;
          push(kind, title, body, link);
          if (on.current) notify(title, body, () => go.current(link));
        }
        // Quantum-safe accounts, by what their own events say
        if (pq && pq.length > 0) {
          // Wallet accounts like any other, named and linked to as they are
          const byId = (id: string) => mine.find((a) => a.id === id);
          const name = (id: string) => {
            const a = byId(id);
            return a ? accountLabel(a, mine, t) : t("pq.badge");
          };
          const who = (a: string) => {
            const own = find(a);
            if (own) return accountLabel(own, mine, t);
            return contactName.current(a)?.name ?? shortHex(a, 8, 6);
          };
          for (const e of pq) {
            const amount = `${formatLax(e.valueWei, 6)} LAX`;
            const block = formatInt(e.block);
            const account = name(e.account);
            const other = e.other ? who(e.other) : "";
            const [kind, title, body] =
              e.kind === "received"
                ? ([
                    "received",
                    t("notify.received", { amount }),
                    t("notify.received.body", { account, from: other, block }),
                  ] as const)
                : e.kind === "sent"
                  ? ([
                      "sent",
                      t("notify.sent", { amount }),
                      t("notify.sent.body", { account, to: other, block }),
                    ] as const)
                  : e.kind === "final"
                    ? (["sent", t("notify.pq.final", { amount }), t("notify.pq.final.body", { account })] as const)
                    : ([
                        "failed",
                        t("notify.pq.failed", { amount }),
                        t("notify.pq.failed.body", { account, block }),
                      ] as const);
            // To the transaction in the account's history, as a standard account's
            const address = byId(e.account)?.address;
            const link = address
              ? `/history?${new URLSearchParams(e.hash ? { account: address, tx: e.hash } : { account: address })}`
              : "/history";
            push(kind, title, body, link);
            if (on.current) notify(title, body, () => go.current(link));
          }
        }
      })
      .catch(() => {})
      .finally(() => {
        reading.current = false;
      });
  }, [watching, head, t, push]);

  // Payment requests (docs/payment-requests-spec.md §13.2): a new one from
  // a contact, and from anyone else only as Settings asks (§11.2); a
  // payer's word that one was paid, which Payments checks on chain
  useEffect(
    () =>
      onEvent<PayEvent>("payrequests", async (e) => {
        const own = accounts.current.find((a) => sameAddress(a.address, e?.account ?? ""));
        const account = own ? accountLabel(own, accounts.current, t) : t("notify.payreq.yourAccount");
        if (e?.kind === "request") {
          // Every request notifies, unless Settings keeps it to contacts' (§11.2)
          if (!e.contact) {
            const cfg = await api.getConfig().catch(() => null);
            if (cfg?.payNotifyContactsOnly) return;
          }
          const title = t("notify.payreq.request");
          const body = t("notify.payreq.request.body", { account });
          push("request", title, body, "/payments");
          if (on.current) notify(title, body, () => go.current("/payments"));
        } else if (e?.kind === "fulfilled" && e.tx && e.account) {
          // A request the wallet made, paid in a block: opened at the payment in the account's history
          const from = e.from ? (contactName.current(e.from)?.name ?? shortHex(e.from, 6, 4)) : "";
          const title = t("notify.payreq.fulfilled", { amount: `${formatLax(e.amountWei ?? "0", 6)} LAX` });
          const body = t("notify.payreq.fulfilled.body", { account, from });
          const link = `/history?${new URLSearchParams({ account: e.account, tx: e.tx })}`;
          const seen = () => api.paySeen(e.id ? [e.id] : []).catch(() => {});
          push("received", title, body, link);
          if (on.current)
            notify(title, body, () => {
              seen();
              go.current(link);
            });
        }
      }),
    [t, push],
  );

  return null;
}
