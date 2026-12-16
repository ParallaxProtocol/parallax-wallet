import {
  type PointerEvent as ReactPointerEvent,
  type ReactNode,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { NavLink, useLocation } from "react-router-dom";
import { animate, AnimatePresence, motion, Reorder, useDragControls, useMotionValue, usePresence } from "motion/react";
import {
  ArrowDownLeft,
  ArrowUpRight,
  BookUser,
  ChevronRight,
  Eye,
  FileCheck,
  FileSignature,
  HandCoins,
  History,
  PenLine,
  Radio,
  Settings2,
  ShieldCheck,
  Sparkles,
  Wallet,
} from "lucide-react";
import { useOfflineMode } from "../../lib/offline";
import { usePayAttention } from "../../lib/payInbox";
import { Pill } from "../ui/Pill";
import { MAC, SIDEBAR_RAIL, SIDEBAR_RAIL_MAC, SIDEBAR_WIDTH, TRAFFIC_LIGHTS_ROW, useSidebar } from "../../lib/sidebar";
import { api, type WalletAccount } from "../../lib/api";
import { formatInt } from "../../lib/format";
import { FADE_IN, FADE_OUT, GLIDE, ROW_IN, SPRING, useStagger } from "../../lib/motion";
import {
  accountLabel,
  canReceive,
  canSend,
  groupAccounts,
  groupKey,
  inOrder,
  useBalances,
  useWallet,
} from "../../lib/wallet";
import { DEVICE_NAME } from "../hardware/Device";
import { LogoMark } from "../ui/LogoMark";
import { useT } from "../../i18n";
import { NODE_BAR_ROOM } from "./NodeBar";
import { TOP_BAR_HEIGHT } from "./TopBar";
import { useSettingsSheet } from "../../lib/settingsSheet";
import { SettingsButton } from "./SettingsSheet";
import { AccountBadge, Balance, GroupedAddress, hasBadge, QuantumSafeBadge } from "../ui/AccountParts";
import { CopyButton } from "../ui/bits";
import { Tooltip } from "../ui/Tooltip";
import { AddressAvatar } from "../ui/AddressAvatar";

const RAIL = MAC ? SIDEBAR_RAIL_MAC : SIDEBAR_RAIL;
/** An item's width in the rail: its icon and the padding around it. */
const RAIL_ITEM = 40;
/** The account card's width open: the sidebar's, less the items' padding. */
const CARD_WIDTH = SIDEBAR_WIDTH - 24;
/** The switcher's list: wider than the card, for names and balances side by side. */
const LIST_WIDTH = 320;
/**
 * The card's growing into the list, on the node bar's spring. It settles
 * all the way: by default a spring stops within half a pixel, and the sheet
 * folding back would give way to the card that far off it.
 */
const SHEET_SPRING = { type: "spring", bounce: 0, visualDuration: 0.35, restDelta: 0.01, restSpeed: 0.1 } as const;
/** What fades as the sidebar collapses goes quickly; what comes back waits for the room. */
const fade = (shown: boolean) => ({
  opacity: shown ? 1 : 0,
  transition: shown ? { ...FADE_IN, delay: 0.08 } : FADE_OUT,
});

/**
 * Sidebar is the window's source list: the account the wallet shows and
 * its destinations, under the app's name in the window's title bar (the
 * rest of which, over the page, is TopBar). The node has the bar along the
 * window's foot (NodeBar). Collapsed (TopBar's button, or Ctrl+\), it
 * narrows to a rail of its icons, their names in tooltips, the page
 * gliding over to take the room.
 */
// The logo and name over the sidebar, as the website's header sets them
// (its 32px mark, its name in Geist at 30px, 12px apart): the mark half the
// title bar's height, the name and the gap to it in the same proportion
const LOGO = 26;
const NAME_SIZE = (LOGO * 30) / 32;
const NAME_GAP = (LOGO * 12) / 32;

export default function Sidebar() {
  const t = useT();
  const { collapsed } = useSidebar();
  // Sending and receiving need an account: until there is one they show, greyed out
  const { info, account } = useWallet();
  const noAccount = !!info && !account;
  const locked = !!info && !info.hasPassword;
  const offline = useOfflineMode();
  const watching = !!info?.accounts.some((a) => a.watchOnly);
  const pay = usePayAttention();
  const payWaiting = pay.incoming + pay.fulfilled;

  return (
    <motion.aside
      className="flex shrink-0 flex-col bg-sidebar"
      initial={false}
      animate={{ width: collapsed ? RAIL : SIDEBAR_WIDTH }}
      transition={SPRING}
    >
      {/* The title bar's part over the sidebar: the line under it runs on
          under the page's part, and the sidebar's own line starts below it.
          On macOS, under the traffic lights' row. In the rail, the logo alone */}
      <motion.div
        className="drag flex shrink-0 items-center overflow-hidden border-b border-border pr-4 whitespace-nowrap"
        initial={false}
        style={{ height: TOP_BAR_HEIGHT, paddingTop: TRAFFIC_LIGHTS_ROW, gap: NAME_GAP }}
        animate={{ paddingLeft: collapsed ? (RAIL - LOGO) / 2 : 16 }}
        transition={SPRING}
      >
        <LogoMark size={LOGO} />
        <motion.span className="flex min-w-0 items-center gap-2.5" initial={false} animate={fade(!collapsed)}>
          <span
            className="truncate font-brand leading-none font-medium tracking-[-0.04em]"
            style={{ fontSize: NAME_SIZE }}
          >
            Parallax Wallet
          </span>
          <ProfileBadge />
        </motion.span>
      </motion.div>

      <div className="flex min-h-0 flex-1 flex-col border-r border-border" style={{ paddingBottom: NODE_BAR_ROOM }}>
        {/* Grouped by scope: what is about the account the switcher shows,
            then what spans every account */}
        <motion.nav
          className="flex flex-col gap-0.5 pt-3"
          aria-label={t("nav.label")}
          initial={false}
          animate={{ paddingInline: collapsed ? (RAIL - RAIL_ITEM) / 2 : 12 }}
          transition={SPRING}
        >
          {locked ? (
            // Until the wallet has its password, only the welcome
            <NavItem to="/" icon={Sparkles} label={t("nav.welcome")} />
          ) : offline ? (
            // The offline signer, laid out as the online wallet is: its home
            // and signing in place of the overview and sending
            <>
              <AccountSwitcher />
              <NavItem to="/" icon={ShieldCheck} label={t("offline.nav.home")} />
              <NavItem to="/sign" icon={PenLine} label={t("offline.nav.sign")} disabled={noAccount} />
              <NavItem to="/receive" icon={ArrowDownLeft} label={t("nav.receive")} disabled={noAccount} />
              <GroupSeparator />
              <NavItem to="/contacts" icon={BookUser} label={t("nav.contacts")} />
              <GroupSeparator />
              <NavItem to="/messages/sign" icon={FileSignature} label={t("nav.signMessage")} disabled={noAccount} />
              <NavItem to="/messages/verify" icon={FileCheck} label={t("nav.verifyMessage")} />
            </>
          ) : (
            <>
              <AccountSwitcher />
              <NavItem to="/" icon={Wallet} label={t("nav.overview")} />
              <NavItem
                to="/send"
                icon={ArrowUpRight}
                label={t("nav.send")}
                // A quantum-safe account sends once it's activated
                disabled={noAccount || (!!account && !canSend(account))}
                // From a watch-only account, a send is signed on the offline signer
                trailing={
                  account?.watchOnly && (
                    <Tooltip content={t("offline.watchOnly.desc")}>
                      <Eye className="size-3.5 text-muted-foreground" strokeWidth={1.75} />
                    </Tooltip>
                  )
                }
              />
              <NavItem
                to="/receive"
                icon={ArrowDownLeft}
                label={t("nav.receive")}
                disabled={noAccount || (!!account && !canReceive(account))}
              />
              <NavItem to="/history" icon={History} label={t("nav.history")} disabled={noAccount} />
              <GroupSeparator />
              {/* Every account's payment requests, asked of it and asked by it */}
              <NavItem
                to="/payments"
                icon={HandCoins}
                label={t("nav.payments")}
                // Requests to answer, and the wallet's own paid since last seen
                trailing={
                  payWaiting > 0 && (
                    <Pill tone="info" className="h-4 min-w-4 justify-center px-1.5 text-[10px] tabular-nums">
                      {payWaiting}
                    </Pill>
                  )
                }
              />
              <NavItem to="/contacts" icon={BookUser} label={t("nav.contacts")} />
              {/* Takes a transaction signed offline for any watch-only account */}
              {watching && <NavItem to="/broadcast" icon={Radio} label={t("offline.nav.broadcast")} />}
              <GroupSeparator />
              {/* Messages aren't signed with a quantum-safe account (docs/virtual-sphincsplus-spec.md §7.8): greyed out while one
                  is shown, as Send is before it's activated. Verifying one is no account's, and stays */}
              <NavItem
                to="/messages/sign"
                icon={FileSignature}
                label={t("nav.signMessage")}
                disabled={noAccount || account?.kind === "pq"}
              />
              <NavItem to="/messages/verify" icon={FileCheck} label={t("nav.verifyMessage")} />
            </>
          )}
        </motion.nav>

        <div className="flex-1" />

        <motion.div
          className="flex flex-col pb-3"
          initial={false}
          animate={{ paddingInline: collapsed ? (RAIL - RAIL_ITEM) / 2 : 12 }}
          transition={SPRING}
        >
          <SettingsButton />
        </motion.div>
      </div>
    </motion.aside>
  );
}

/**
 * AccountSwitcher shows the account the wallet pages are about, and opens
 * a list of the others to switch to. Escape or a click outside closes it.
 */
function AccountSwitcher() {
  const t = useT();
  const { openAt } = useSettingsSheet();
  const { info, account, select, refresh } = useWallet();
  const balances = useBalances();
  // An offline signer has no chain to read balances from
  const offline = useOfflineMode();
  const [open, setOpen] = useState(false);
  const [cardHeight, setCardHeight] = useState(0);
  // From opening until the sheet has folded all the way back, the card under
  // it is hidden, so the sheet's glass isn't laid over the card's own
  const [sheetShown, setSheetShown] = useState(false);
  const [hovered, setHovered] = useState(false);
  // Left for Settings, the sheet folds back under its panel, not over it
  const [toSettings, setToSettings] = useState(false);
  const box = useRef<HTMLDivElement>(null);
  const card = useRef<HTMLDivElement>(null);
  const { pathname } = useLocation();
  const stagger = useStagger();
  const { collapsed } = useSidebar();
  const [scroller, setScroller] = useState<HTMLDivElement | null>(null);
  const more = useMoreBelow(scroller);
  // The order being dragged into: shown in the wallet's place from the
  // first move until the wallet has kept it. The ref is what a drag's end
  // reads, set as each move is
  const [order, setOrderState] = useState<Order | null>(null);
  const orderRef = useRef<Order | null>(null);
  const setOrder = (o: Order) => {
    orderRef.current = o;
    setOrderState(o);
  };
  // What's being dragged, lifted over the rest; and that the press was a
  // drag, so letting go doesn't choose the account too
  const [dragging, setDragging] = useState<string | null>(null);
  const dragged = useRef(false);

  // Another page closes it, however it was reached
  useEffect(() => setOpen(false), [pathname]);

  // A press anywhere else closes it, heard before the page can swallow it;
  // so does the window losing focus (a press on another window or the
  // desktop). The window's drag areas would keep a press from the page
  // altogether, so while the list is open they don't drag
  useEffect(() => {
    if (!open) return;
    document.body.classList.add("drag-off");
    const onDown = (e: PointerEvent) => {
      if (!box.current?.contains(e.target as Node)) setOpen(false);
    };
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") setOpen(false);
    };
    const onBlur = () => setOpen(false);
    window.addEventListener("pointerdown", onDown, true);
    window.addEventListener("keydown", onKey);
    window.addEventListener("blur", onBlur);
    return () => {
      document.body.classList.remove("drag-off");
      window.removeEventListener("pointerdown", onDown, true);
      window.removeEventListener("keydown", onKey);
      window.removeEventListener("blur", onBlur);
    };
  }, [open]);

  // The check moves to the chosen account before the list closes
  const choose = (id: string) => {
    if (id === account?.id) return setOpen(false);
    select(id);
    window.setTimeout(() => setOpen(false), 180);
  };

  if (!info || !account) return null;
  const accounts = info.accounts;
  // Grouped as Settings shows them, the empty groups left out, in the order being dragged into
  const grouped = groupAccounts(info).filter((g) => g.accounts.length > 0);
  const shown = order
    ? inOrder(grouped, groupKey, order.groups).map((g) => ({
        ...g,
        accounts: inOrder(g.accounts, (a) => a.id, order.accounts[groupKey(g)]),
      }))
    : grouped;
  const current: Order = order ?? {
    groups: shown.map(groupKey),
    accounts: Object.fromEntries(shown.map((g) => [groupKey(g), g.accounts.map((a) => a.id)])),
  };

  const startDrag = (key: string) => {
    dragged.current = true;
    setDragging(key);
  };
  // Let go: the wallet keeps the order, every account's in its group's place
  const endDrag = () => {
    setDragging(null);
    const o = orderRef.current;
    if (!o) return;
    api
      .walletSetOrder(
        o.groups,
        o.groups.flatMap((g) => o.accounts[g] ?? []),
      )
      .then(refresh)
      .catch(() => {})
      .finally(() => {
        if (orderRef.current === o) {
          orderRef.current = null;
          setOrderState(null);
        }
      });
  };

  const name = accountLabel(account, accounts, t);

  // The accounts by group, and the way to manage them: the list, in the
  // card grown into it or beside the rail
  const list = (
    <>
      {/* As tall as the window leaves room for under the card, scrolling past
          that: its rows keep their height (a column would squeeze them first;
          the accounts' are menu items, which don't shrink) */}
      <div className="relative flex min-h-0 flex-col">
        <motion.div
          ref={setScroller}
          // Positioned, so its rows' offsetTop is measured from it; its
          // scroll measured too, for the rows dragged in it
          layoutScroll
          className="relative flex max-h-[calc(100dvh-22rem)] min-h-0 flex-col overflow-y-auto overscroll-contain"
          {...stagger}
        >
          {/* The groups, dragged by their names, and in each its accounts, dragged within it */}
          <Reorder.Group
            as="div"
            axis="y"
            values={current.groups}
            onReorder={(groups: string[]) => setOrder({ ...current, groups })}
            className="flex flex-col"
          >
            {shown.map((g) => {
              const key = groupKey(g);
              return (
                <DragGroup
                  key={key}
                  value={key}
                  lifted={dragging === key}
                  onDragStart={() => startDrag(key)}
                  onDragEnd={endDrag}
                  // What keeps the accounts under it, a hairline above it parting it
                  // from the group before, on the list's own glass
                  className="mt-1.5 border-t border-border pt-1.5 first:mt-0 first:border-t-0 first:pt-0"
                  header={(grab) => (
                    // A phrase or a hardware wallet by its own name, single keys and watch-only accounts by their kind
                    <motion.div
                      variants={ROW_IN}
                      onPointerDown={grab}
                      className="shrink-0 touch-none truncate px-2.5 pt-1.5 pb-1.5 font-semibold text-foreground/75"
                    >
                      {g.kind === "phrase"
                        ? g.seed.name
                        : g.kind === "keys"
                          ? t("wallet.accounts.keys")
                          : g.kind === "hardware"
                            ? (g.wallet?.name ?? DEVICE_NAME[g.device])
                            : t("offline.watchOnly")}
                    </motion.div>
                  )}
                >
                  <Reorder.Group
                    as="div"
                    axis="y"
                    values={current.accounts[key] ?? []}
                    onReorder={(ids: string[]) =>
                      setOrder({ ...current, accounts: { ...current.accounts, [key]: ids } })
                    }
                    className="flex flex-col gap-px"
                  >
                    {g.accounts.map((a) => {
                      const here = a.id === account.id;
                      return (
                        <Reorder.Item
                          key={a.id}
                          value={a.id}
                          as="button"
                          type="button"
                          role="option"
                          aria-selected={here}
                          variants={ROW_IN}
                          onPointerDownCapture={() => (dragged.current = false)}
                          onDragStart={() => startDrag(a.id)}
                          onDragEnd={endDrag}
                          onClick={() => {
                            if (!dragged.current) choose(a.id);
                          }}
                          className={`menu-item relative touch-none gap-2.5 py-1.5 ${
                            dragging === a.id ? "bg-popover shadow-[0_8px_24px_-8px_rgb(0_0_0/45%)]" : ""
                          }`}
                        >
                          {/* The chosen account is lit as the sidebar's page is, and the light glides to a new choice */}
                          {here && (
                            <motion.span
                              layoutId="switcher-selection"
                              transition={GLIDE}
                              className="absolute inset-0 rounded-lg bg-selected shadow-[0_1px_0_rgb(255_255_255/3%)_inset]"
                            />
                          )}
                          <span className="relative flex">
                            <AddressAvatar address={a.address} size={24} />
                          </span>
                          <span className="relative flex min-w-0 flex-1 flex-col">
                            <span className="flex min-w-0 items-baseline gap-2">
                              <span className={`min-w-0 flex-1 truncate text-[15px] ${here ? "font-medium" : ""}`}>
                                {accountLabel(a, accounts, t)}
                              </span>
                              {!offline && (
                                <span className="shrink-0 text-muted-foreground tabular-nums">
                                  <Balance wei={balances[a.id]} />
                                </span>
                              )}
                            </span>
                            {/* A quantum-safe account is told by its badge, under its balance; the group's header names the others' kind */}
                            <span className="flex min-w-0 items-center gap-2">
                              <span className="min-w-0 flex-1">
                                <CardAddress address={a.address} />
                              </span>
                              {a.kind === "pq" && <QuantumSafeBadge className="h-4 px-1.5 text-[10px]" />}
                            </span>
                          </span>
                        </Reorder.Item>
                      );
                    })}
                  </Reorder.Group>
                </DragGroup>
              );
            })}
          </Reorder.Group>
        </motion.div>
        {/* With accounts still below, the list's foot frosts over, thinning
            upward to nothing, as the page does under its toolbar; edge to
            edge, out past the list's padding (6px, in the sheet and the menu) */}
        <div
          aria-hidden
          className={`pointer-events-none absolute -inset-x-1.5 bottom-0 h-8 bg-popover/80 [mask-image:linear-gradient(to_top,black_25%,transparent)] backdrop-blur-md transition-opacity duration-300 ${
            more ? "opacity-100" : "opacity-0"
          }`}
        />
      </div>
      {/* The command after the accounts, parted from them as a menu parts its groups */}
      <div className="mx-2.5 my-1 border-t border-border" />
      <button
        type="button"
        onClick={() => {
          setToSettings(true);
          setOpen(false);
          openAt("accounts");
        }}
        // A menu command, as macOS draws one: body text, a small symbol in
        // the avatars' column so its name lines up with the accounts'
        className="menu-item h-8 gap-2.5"
      >
        <span className="grid size-6 shrink-0 place-items-center text-muted-foreground">
          <Settings2 className="size-4" strokeWidth={1.75} />
        </span>
        {t("nav.manageAccounts")}
      </button>
    </>
  );

  return (
    <div ref={box} className="relative mb-2">
      {/* One card that morphs between its two shapes on the sidebar's own
          spring: full, as wide as the sidebar's items, and in the rail a
          tile around the avatar. Its size, corners and padding move, the
          avatar shrinks in place, and what doesn't fit the tile fades as
          it's clipped, laid out at its full width so it never reflows. A
          button covering the card opens the list; the copy button sits
          above it. Pointed at, the card grows a little; pressed, it sinks */}
      <motion.div
        ref={card}
        className="glass relative overflow-hidden transition-[border-color,background-color] duration-200 hover:border-border-strong"
        // Collapsing the sidebar with the list open folds the card into the rail at once, under the sheet
        style={{ visibility: sheetShown && !collapsed ? "hidden" : undefined }}
        initial={false}
        animate={{
          // Its height follows what's in it: the avatar's row, and the balance's as it folds
          width: collapsed ? RAIL_ITEM : CARD_WIDTH,
          borderRadius: collapsed ? 12 : 14,
          scale: hovered && !open ? 1.025 : 1,
        }}
        // Pointed at, it rises a little to be pressed, and sinks as it is.
        // The hover is kept here rather than in whileHover: under the sheet
        // the card never hears the pointer leave, and would come back risen
        onPointerEnter={(e) => e.pointerType === "mouse" && setHovered(true)}
        onPointerLeave={() => setHovered(false)}
        whileTap={open ? undefined : { scale: 0.98 }}
        transition={SPRING}
      >
        <Tooltip content={collapsed ? name : null}>
          <button
            type="button"
            onClick={() => {
              // The list grows out of the card from the card's own height
              setCardHeight(card.current?.offsetHeight ?? 0);
              if (!collapsed) {
                setSheetShown(true);
                setHovered(false);
              }
              setOpen((o) => !o);
            }}
            aria-haspopup="listbox"
            aria-expanded={open}
            aria-label={name}
            className="switcher-opener absolute inset-0 rounded-[inherit]"
          />
        </Tooltip>
        <motion.div
          className="pointer-events-none relative flex items-center"
          initial={false}
          animate={{ padding: `${collapsed ? (RAIL_ITEM - 28) / 2 : 12}px`, columnGap: `${collapsed ? 0 : 12}px` }}
          transition={SPRING}
        >
          {/* The avatar, drawn to its box's size as the box shrinks; on a switch the new one fades in over the old */}
          <motion.div
            className="relative shrink-0"
            initial={false}
            animate={{ width: collapsed ? 28 : 36, height: collapsed ? 28 : 36 }}
            transition={SPRING}
          >
            <AnimatePresence initial={false}>
              <motion.div
                key={account.id}
                className="absolute inset-0"
                initial={{ opacity: 0 }}
                animate={{ opacity: 1, transition: FADE_IN }}
                exit={{ opacity: 0, transition: FADE_OUT }}
              >
                <AddressAvatar address={account.address} size={36} className="size-full" />
              </motion.div>
            </AnimatePresence>
          </motion.div>
          {/* Takes the width left, but not height: the row is as tall as the
              avatar, so the tile stays square with the text hidden in it */}
          <div className="relative min-w-0 flex-1 self-stretch overflow-x-clip">
            <motion.div
              className="absolute inset-0 flex items-center gap-3"
              // The room the card leaves it, never less than open: the border
              // is drawn to whole device pixels, so the room isn't known here
              style={{ minWidth: CARD_WIDTH - 2 - 24 - 36 - 12 }}
              initial={false}
              animate={fade(!collapsed)}
            >
              {/* Who the account is: on a switch the old one fades as the new one rises */}
              <div className="grid min-w-0 flex-1">
                <AnimatePresence mode="popLayout" initial={false}>
                  <motion.div
                    key={account.id}
                    className="col-start-1 row-start-1 min-w-0"
                    initial={{ opacity: 0, y: 6 }}
                    animate={{ opacity: 1, y: 0, transition: SPRING }}
                    exit={{ opacity: 0, transition: FADE_OUT }}
                  >
                    <div className="flex min-w-0 items-center gap-1.5">
                      <span className="truncate text-[15px] font-semibold">{name}</span>
                      {hasBadge(account) && (
                        <span className={collapsed ? "" : "pointer-events-auto"}>
                          <AccountBadge account={account} className="h-4 px-1.5 text-[10px]" />
                        </span>
                      )}
                    </div>
                    <div className="flex min-w-0 items-center gap-0.5">
                      <CardAddress address={account.address} />
                      {/* Copying doesn't press the card: it sinks only for opening the list */}
                      <span
                        className={collapsed ? "" : "pointer-events-auto"}
                        onPointerDown={(e) => e.stopPropagation()}
                      >
                        <CopyButton value={account.address} className="-my-1 size-6" />
                      </span>
                    </div>
                  </motion.div>
                </AnimatePresence>
              </div>
            </motion.div>
          </div>
        </motion.div>
        {/* What it holds, under a hairline, folding away into the tile; an offline signer has no chain to read it from */}
        {!offline && (
          <motion.div
            className="pointer-events-none relative overflow-hidden"
            initial={false}
            animate={{ height: collapsed ? 0 : "auto", opacity: collapsed ? 0 : 1 }}
            transition={{ ...SPRING, opacity: fade(!collapsed).transition }}
          >
            <div
              className="mx-3 flex items-center justify-between gap-3 border-t border-border py-2.5 whitespace-nowrap"
              // As wide as the card leaves it, as the sheet's is, and never less
              // than open: the border is drawn to whole device pixels (0.6px at
              // some scales), so a width set here would miss the sheet's
              style={{ minWidth: CARD_WIDTH - 24 - 2 }}
            >
              <span className="text-muted-foreground">{t("wallet.balance")}</span>
              {/* Another account's balance slides in quickly in place of the last, rather
                  than counting over from it; the same account's still glides to a new amount */}
              <span className="relative truncate tabular-nums">
                <AnimatePresence mode="popLayout" initial={false}>
                  <motion.span
                    key={account.id}
                    className="inline-block"
                    initial={{ opacity: 0, y: 6 }}
                    animate={{ opacity: 1, y: 0, transition: FADE_IN }}
                    exit={{ opacity: 0, y: -6, transition: FADE_OUT }}
                  >
                    <Balance wei={balances[account.id]} counted />
                  </motion.span>
                </AnimatePresence>
              </span>
            </div>
          </motion.div>
        )}
      </motion.div>
      {/* Open from the card, the card itself grows into the list, as the
          node bar grows into the node's page: the account shown stays at
          its top, and the others arrive under it */}
      {/* Its layer is held outside the presence: a sheet on its way out is
          drawn as it last was, so its own class couldn't change as it goes */}
      <div className={`absolute top-0 left-0 ${toSettings ? "z-20" : "z-50"}`}>
        <AnimatePresence
          onExitComplete={() => {
            setSheetShown(false);
            setToSettings(false);
          }}
        >
          {open && !collapsed && (
            <motion.div
              key="sheet"
              className="absolute top-0 left-0"
              initial={{ width: CARD_WIDTH, height: cardHeight }}
              animate={{ width: LIST_WIDTH, height: "auto" }}
              exit={{ width: CARD_WIDTH, height: cardHeight }}
              transition={SHEET_SPRING}
            >
              <div className="glass relative h-full overflow-hidden">
                {/* The card's glass deepens into a menu's, readable over the page */}
                <motion.div
                  aria-hidden
                  className="pointer-events-none absolute inset-0 bg-popover"
                  initial={{ opacity: 0 }}
                  animate={{ opacity: 0.92 }}
                  exit={{ opacity: 0 }}
                  transition={SHEET_SPRING}
                />
                <div className="relative">
                  {/* The card's face, its header now: a press anywhere on it (the
                  balance too) folds the list back, as one on the card opens it;
                  the copy button sits above the press. Folding, the sheet still
                  covers the card, so a press then opens it again from where it is
                  (the sheet on its way out keeps this handler, so it toggles) */}
                  <div className="relative">
                    <button
                      type="button"
                      onClick={() => setOpen((o) => !o)}
                      aria-expanded
                      aria-label={name}
                      className="absolute inset-0"
                    />
                    <div className="pointer-events-none relative flex items-center gap-3 p-3">
                      <AddressAvatar address={account.address} size={36} />
                      {/* As tall as the avatar and centred on it, overflowing it evenly, as
                      the card's is: let it set the row's height and the face would sit
                      lower than the card's, rising as the card takes its place */}
                      <span className="flex h-9 min-w-0 flex-1 flex-col justify-center">
                        <span className="flex min-w-0 items-center gap-1.5">
                          <span className="truncate text-[15px] font-semibold">{name}</span>
                          {hasBadge(account) && (
                            <span className="pointer-events-auto">
                              <AccountBadge account={account} className="h-4 px-1.5 text-[10px]" />
                            </span>
                          )}
                        </span>
                        <span className="flex min-w-0 items-center gap-0.5">
                          <GrowingAddress address={account.address} />
                          <span className="pointer-events-auto">
                            <CopyButton value={account.address} className="-my-1 size-6 shrink-0" />
                          </span>
                        </span>
                      </span>
                    </div>
                    {!offline && (
                      <div className="pointer-events-none relative mx-3 flex items-center justify-between gap-3 border-t border-border py-2.5 whitespace-nowrap">
                        <span className="text-muted-foreground">{t("wallet.balance")}</span>
                        {/* Wrapped as the card's is, so it lays out to the same fraction of a
                            pixel and doesn't shift as the card takes its place */}
                        <span className="relative truncate tabular-nums">
                          <span className="inline-block">
                            <Balance wei={balances[account.id]} counted />
                          </span>
                        </span>
                      </div>
                    )}
                  </div>
                  <motion.div
                    role="listbox"
                    aria-label={t("nav.accounts")}
                    className="flex flex-col gap-px px-1.5 pb-1.5"
                    initial={{ opacity: 0, y: -6 }}
                    animate={{ opacity: 1, y: 0, transition: { delay: 0.12, duration: 0.3, ease: [0.16, 1, 0.3, 1] } }}
                    exit={{ opacity: 0, transition: { duration: 0.1 } }}
                  >
                    {list}
                  </motion.div>
                </div>
              </div>
              {/* Floating over the page as a popover does, not resting as the card:
                its shadow rises as it grows and settles as it folds back, outside
                the glass's clip */}
              <motion.div
                aria-hidden
                className="pointer-events-none absolute inset-0 rounded-[14px]"
                style={{ boxShadow: "var(--shadow-popover)" }}
                initial={{ opacity: 0 }}
                animate={{ opacity: 1 }}
                exit={{ opacity: 0 }}
                transition={SHEET_SPRING}
              />
            </motion.div>
          )}
        </AnimatePresence>
      </div>
      {/* From the rail's avatar, beside it: there is no card there to grow */}
      <AnimatePresence>
        {open && collapsed && (
          <motion.div
            key="list"
            role="listbox"
            aria-label={t("nav.accounts")}
            className="menu absolute top-0 left-full z-50 ml-2 flex origin-top-left flex-col gap-px p-1.5"
            style={{ width: LIST_WIDTH }}
            initial={{ opacity: 0, scale: 0.96, y: -4 }}
            animate={{ opacity: 1, scale: 1, y: 0, transition: SPRING }}
            exit={{ opacity: 0, scale: 0.98, transition: FADE_OUT }}
          >
            {list}
          </motion.div>
        )}
      </AnimatePresence>
    </div>
  );
}

/** The order the switcher's groups and their accounts are being dragged into: group keys, and each group's addresses. */
type Order = { groups: string[]; accounts: Record<string, string[]> };

/**
 * DragGroup is one of the switcher's groups as an item of their reorder:
 * dragged by its name alone (`header` is handed what starts the drag), so
 * a press on one of its accounts drags that account instead. Lifted, it
 * floats over the rest on the list's surface.
 */
function DragGroup({
  value,
  lifted,
  onDragStart,
  onDragEnd,
  className,
  header,
  children,
}: {
  value: string;
  lifted: boolean;
  onDragStart: () => void;
  onDragEnd: () => void;
  className: string;
  header: (grab: (e: ReactPointerEvent) => void) => ReactNode;
  children: ReactNode;
}) {
  const controls = useDragControls();
  return (
    <Reorder.Item
      as="div"
      value={value}
      dragListener={false}
      dragControls={controls}
      onDragStart={onDragStart}
      onDragEnd={onDragEnd}
      className={`relative rounded-lg ${className} ${lifted ? "bg-popover shadow-[0_8px_24px_-8px_rgb(0_0_0/45%)]" : ""}`}
    >
      {header((e) => controls.start(e))}
      {children}
    </Reorder.Item>
  );
}

/** Whether a scroller has more below what it shows: as it scrolls, and as it or its rows resize. */
function useMoreBelow(el: HTMLElement | null) {
  const [more, setMore] = useState(false);
  useEffect(() => {
    if (!el) return setMore(false);
    // By the last row's place in the layout, not scrollHeight: rows sliding
    // in from below would count, and nothing would check again once they land
    const check = () => {
      const last = el.lastElementChild as HTMLElement | null;
      const end = last ? last.offsetTop + last.offsetHeight : 0;
      setMore(end - el.scrollTop - el.clientHeight > 1);
    };
    check();
    const ro = new ResizeObserver(check);
    const observe = () => {
      ro.observe(el);
      for (const row of el.children) ro.observe(row);
    };
    observe();
    // Rows that come or go while it's open (an account added) are watched too
    const mo = new MutationObserver(() => {
      observe();
      check();
    });
    mo.observe(el, { childList: true });
    el.addEventListener("scroll", check, { passive: true });
    return () => {
      ro.disconnect();
      mo.disconnect();
      el.removeEventListener("scroll", check);
    };
  }, [el]);
  return more;
}

/** CardAddress is an address short, as the switcher shows them: a group at each end, grouped as a card number is. */
function CardAddress({ address }: { address: string }) {
  return <GroupedAddress address={address} ends={1} className="truncate text-muted-foreground" />;
}

/**
 * GrowingAddress is the card's short address opening out as the card grows
 * into the list: a second group at each end, on the same line with the
 * ellipsis between, fading in over the short one and back into it as the
 * list closes. Its width moves between the two's on the card's spring, so
 * what follows it (the copy button) glides with it rather than jumping
 * once the card is back.
 */
function GrowingAddress({ address }: { address: string }) {
  const [present, safeToRemove] = usePresence();
  const short = useRef<HTMLSpanElement>(null);
  const long = useRef<HTMLSpanElement>(null);
  const width = useMotionValue(0);
  useLayoutEffect(() => {
    // To the fraction of a pixel (offsetWidth rounds): the short one is the
    // card's own, which the copy button has to land beside exactly
    const from = short.current?.getBoundingClientRect().width ?? 0;
    const to = long.current?.getBoundingClientRect().width ?? 0;
    if (present) {
      // From the short one when it opens; reopened while folding, from where it is
      if (width.get() === 0) width.set(from);
      const growing = animate(width, to, SHEET_SPRING);
      return () => growing.stop();
    }
    let reopened = false;
    const folding = animate(width, from, SHEET_SPRING);
    folding.then(() => !reopened && safeToRemove?.());
    return () => {
      reopened = true;
      folding.stop();
    };
  }, [present, width, safeToRemove]);
  return (
    <motion.span
      style={{ width }}
      // A flex box, as the card's row is, not a block: a block's line, in the
      // body's font, would sit the mono address lower and stand a little
      // taller than the card's, so the sheet's face would rise as it gives way
      className="relative flex min-w-0 overflow-hidden whitespace-nowrap text-muted-foreground"
    >
      <motion.span
        ref={short}
        aria-hidden
        className="absolute top-0 left-0 flex"
        initial={{ opacity: 1 }}
        animate={{ opacity: present ? 0 : 1, transition: present ? FADE_OUT : FADE_IN }}
      >
        <CardAddress address={address} />
      </motion.span>
      <motion.span
        ref={long}
        className="inline-flex"
        initial={{ opacity: 0 }}
        animate={{ opacity: present ? 1 : 0, transition: present ? { ...FADE_IN, delay: 0.08 } : FADE_OUT }}
      >
        <GroupedAddress address={address} ends={2} />
      </motion.span>
    </motion.span>
  );
}

/** ProfileBadge names the development profile this copy runs as, so two copies side by side can be told apart. */
function ProfileBadge() {
  const [profile, setProfile] = useState("");
  useEffect(() => {
    api
      .profile()
      .then((p) => setProfile(p ?? ""))
      .catch(() => {});
  }, []);
  if (!profile) return null;
  return (
    <span className="truncate rounded-full bg-brand/15 px-2 py-0.5 font-mono text-xs font-medium text-brand">
      {profile}
    </span>
  );
}

/** GroupSeparator parts one group of the sidebar's items from the next. */
function GroupSeparator() {
  return <div role="separator" className="mx-2.5 my-2.5 border-t border-border" />;
}

function NavItem({
  to,
  icon: Icon,
  label,
  disabled,
  trailing,
}: {
  to: string;
  icon: typeof Wallet;
  label: string;
  /** Shown but not reachable, until what it needs exists. */
  disabled?: boolean;
  /** A mark at the row's end, fading with its name in the rail. */
  trailing?: ReactNode;
}) {
  // In the rail the name fades, and shows as the icon's tooltip instead
  const { collapsed } = useSidebar();
  const name = (
    <motion.span className="relative flex-1 truncate" initial={false} animate={fade(!collapsed)}>
      {label}
    </motion.span>
  );
  const mark = trailing && (
    <motion.span className="relative flex shrink-0" initial={false} animate={fade(!collapsed)}>
      {trailing}
    </motion.span>
  );
  if (disabled) {
    return (
      <Tooltip content={collapsed ? label : null}>
        <span
          aria-disabled="true"
          className="flex h-8 shrink-0 cursor-default items-center gap-2.5 rounded-lg px-3 text-base text-foreground/35"
        >
          <Icon className="size-4 shrink-0 text-brand opacity-35" strokeWidth={1.75} />
          {name}
          {mark}
        </span>
      </Tooltip>
    );
  }
  return (
    <Tooltip content={collapsed ? label : null}>
      <NavLink
        aria-label={collapsed ? label : undefined}
        to={to}
        end={to === "/"}
        className={({ isActive }) =>
          // As a macOS sidebar's rows: the selection alone drawn (no hover),
          // every symbol in the accent colour, the chosen one's name brighter and
          // bolder, as in Settings' own list
          `group relative flex h-8 items-center gap-2.5 rounded-lg px-3 text-base transition-colors duration-200 ${
            isActive ? "font-medium text-foreground" : "text-foreground/80"
          }`
        }
      >
        {({ isActive }) => (
          <>
            {/* The selection glides from item to item */}
            {isActive && (
              <motion.span
                // Measured on every render, not only as this item is chosen: what
                // moves the items after (the account card settling) mustn't leave
                // it gliding from where they were
                layoutId="sidebar-selection"
                transition={GLIDE}
                className="absolute inset-0 rounded-lg bg-selected shadow-[0_1px_0_rgb(255_255_255/3%)_inset]"
              />
            )}
            <Icon
              className="relative size-4 shrink-0 text-brand transition-transform duration-200 group-active:scale-90"
              strokeWidth={1.75}
            />
            {name}
            {mark}
          </>
        )}
      </NavLink>
    </Tooltip>
  );
}
