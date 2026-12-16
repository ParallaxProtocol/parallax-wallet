import { useEffect, useRef, type ReactNode } from "react";
import { AnimatePresence, motion } from "motion/react";
import {
  ArrowDown,
  ArrowLeftRight,
  ArrowUp,
  BadgeCheck,
  Ban,
  Clock,
  Hourglass,
  LoaderCircle,
  Pickaxe,
  X,
  type LucideIcon,
} from "lucide-react";
import { TILE } from "./IconTile";

/**
 * What a request came to, or a transaction is, as its tile shows it: the
 * same colours and motion for both, so a payment reads the same wherever
 * it's shown.
 */
export type Status =
  | "open"
  | "paying"
  | "paid"
  | "settled"
  | "cancelled"
  | "expired"
  | "declined"
  | "dismissed"
  // A transaction's
  | "received"
  | "sent"
  | "self"
  | "mined"
  | "failed"
  | "pending";

const LOOK: Record<Status, { color: string; icon: LucideIcon | null; ink: string }> = {
  open: { color: TILE.blue, icon: Clock, ink: "text-info-ink" },
  paying: { color: TILE.indigo, icon: LoaderCircle, ink: "text-info-ink" },
  // Drawn by hand, so the check can draw itself in
  paid: { color: TILE.green, icon: null, ink: "text-good-ink" },
  settled: { color: TILE.green, icon: BadgeCheck, ink: "text-good-ink" },
  cancelled: { color: TILE.gray, icon: Ban, ink: "text-muted-foreground" },
  expired: { color: TILE.orange, icon: Hourglass, ink: "text-warn-ink" },
  declined: { color: TILE.red, icon: X, ink: "text-critical-ink" },
  dismissed: { color: TILE.gray, icon: Ban, ink: "text-muted-foreground" },
  received: { color: TILE.green, icon: ArrowDown, ink: "text-good-ink" },
  sent: { color: TILE.blue, icon: ArrowUp, ink: "text-info-ink" },
  self: { color: TILE.graphite, icon: ArrowLeftRight, ink: "text-muted-foreground" },
  mined: { color: TILE.purple, icon: Pickaxe, ink: "text-[#8b5cf6]" },
  failed: { color: TILE.red, icon: X, ink: "text-critical-ink" },
  pending: { color: TILE.indigo, icon: LoaderCircle, ink: "text-info-ink" },
};

/** Those whose tile spins and pulses: on their way. */
const MOVING = new Set<Status>(["paying", "pending"]);
/** Those that pop in when they become so while shown: done, and it went through. */
const LANDED = new Set<Status>(["paid", "settled", "received", "sent", "mined"]);

// A rounded square starting at the top's middle and running clockwise, so
// the ring drains toward twelve o'clock as a watch's does
const RING =
  "M20 1.25H27.75A11 11 0 0 1 38.75 12.25V27.75A11 11 0 0 1 27.75 38.75H12.25A11 11 0 0 1 1.25 27.75V12.25A11 11 0 0 1 12.25 1.25Z";

const SPRING = { type: "spring", stiffness: 420, damping: 26 } as const;

/**
 * StatusTile is what leads a payment request's row: a tile in the colour of
 * what became of it (as IconTile marks a place), with an icon that says it
 * and motion that means something: an open request's ring drains toward
 * its expiry, one on its way spins and pulses, a paid one pops and draws its
 * check, a completed one catches the light now and then. A change of state
 * is animated in place, its colour and icon crossing over, so a request
 * watched fills in; when first shown it's drawn as it is, without the
 * flourish. `ring` (0–1) is drawn around it: an open request's time left,
 * a transaction's way to final; `dot` marks one not seen yet; `small` is
 * the mark on an avatar's corner; `arrive` plays the flourish as it first
 * shows, for a step that is the moment it happened.
 */
export function StatusTile({
  status,
  ring: fill,
  dot,
  small,
  arrive = false,
  className = "",
}: {
  status: Status;
  arrive?: boolean;
  ring?: number;
  dot?: boolean;
  small?: boolean;
  className?: string;
}) {
  const look = LOOK[status];
  // A state changed into while shown, not the one first drawn: only then the flourish
  // Arriving, it plays the flourish as it first shows too: a step that is the moment it happened (a message signed)
  const prev = useRef<Status | null>(arrive ? null : status);
  const arrived = status !== prev.current;
  useEffect(() => {
    prev.current = status;
  }, [status]);
  const ring = !small && fill !== undefined;
  const left = Math.min(1, Math.max(0, fill ?? 0));

  const glyph = (
    <AnimatePresence initial={false} mode="popLayout">
      <motion.span
        key={status}
        className="grid place-items-center"
        initial={{ opacity: 0, scale: 0.4, rotate: -30 }}
        animate={{ opacity: 1, scale: 1, rotate: 0 }}
        exit={{ opacity: 0, scale: 0.4, rotate: 30 }}
        transition={SPRING}
      >
        {look.icon ? (
          <look.icon
            className={`${small ? "size-2.5" : "size-[18px]"} ${MOVING.has(status) ? "animate-spin [animation-duration:1.4s]" : ""}`}
            strokeWidth={small ? 3 : 2.25}
          />
        ) : (
          <Check small={small} draw={arrived} />
        )}
      </motion.span>
    </AnimatePresence>
  );

  if (small)
    return (
      <motion.span
        aria-hidden
        className={`grid size-4 shrink-0 place-items-center rounded-[5px] text-white shadow-[inset_0_1px_0_rgb(255_255_255/25%),0_1px_2px_rgb(0_0_0/30%)] ring-2 ring-surface ${className}`}
        initial={false}
        animate={{ backgroundColor: look.color }}
        transition={{ duration: 0.35 }}
      >
        {glyph}
      </motion.span>
    );

  return (
    <span aria-hidden className={`relative grid size-10 shrink-0 place-items-center ${className}`}>
      <AnimatePresence initial={false}>
        {ring && (
          <motion.svg
            key="ring"
            viewBox="0 0 40 40"
            className="absolute inset-0 size-full"
            initial={{ opacity: 0 }}
            animate={{ opacity: 1 }}
            exit={{ opacity: 0 }}
          >
            <path d={RING} fill="none" strokeWidth={2.5} stroke={look.color} strokeOpacity={0.22} />
            <motion.path
              d={RING}
              fill="none"
              strokeWidth={2.5}
              strokeLinecap="round"
              stroke={look.color}
              pathLength={100}
              strokeDasharray="100 100"
              initial={false}
              animate={{ strokeDashoffset: 100 * (1 - left) }}
              transition={{ duration: 0.8, ease: "easeOut" }}
            />
          </motion.svg>
        )}
      </AnimatePresence>
      {MOVING.has(status) && (
        <span
          className="status-pulse absolute inset-[3px] rounded-[10px] border-2"
          style={{ borderColor: look.color }}
        />
      )}
      <motion.span
        className={`relative grid size-[34px] place-items-center overflow-hidden rounded-[10px] text-white transition-shadow duration-300 ${
          status === "cancelled" || status === "dismissed" ? "opacity-70" : ""
        }`}
        style={{
          boxShadow: `inset 0 1px 0 rgb(255 255 255 / 25%), 0 1px 2px rgb(0 0 0 / 25%), 0 4px 14px -4px color-mix(in oklab, ${look.color}, transparent 40%)`,
        }}
        initial={arrive && LANDED.has(status) ? { scale: 0.6, backgroundColor: look.color } : false}
        animate={{
          backgroundColor: look.color,
          scale: ring ? 0.86 : arrived && LANDED.has(status) ? [0.6, 1.08, 1] : 1,
        }}
        transition={{ backgroundColor: { duration: 0.35 }, scale: SPRING }}
      >
        {/* The light from above that IconTile's gradient gives, over a colour that can change */}
        <span className="pointer-events-none absolute inset-0 bg-gradient-to-b from-white/20 to-transparent" />
        {status === "settled" && <span className="status-shine pointer-events-none absolute -inset-[40%]" />}
        <span className="relative">{glyph}</span>
      </motion.span>
      {dot && (
        <motion.span
          className="absolute -top-0.5 -right-0.5 size-2.5 rounded-full bg-info ring-2 ring-surface"
          initial={{ scale: 0 }}
          animate={{ scale: 1 }}
          transition={SPRING}
        />
      )}
    </span>
  );
}

/** Check, drawn as a stroke so it can draw itself in when a request is paid while shown. */
function Check({ small, draw }: { small?: boolean; draw: boolean }) {
  return (
    <svg
      viewBox="0 0 24 24"
      className={small ? "size-2.5" : "size-[18px]"}
      fill="none"
      stroke="currentColor"
      strokeWidth={small ? 3.5 : 2.5}
      strokeLinecap="round"
      strokeLinejoin="round"
    >
      <motion.path
        d="M5.5 12.5l4.25 4.25L18.5 7.5"
        initial={draw ? { pathLength: 0 } : false}
        animate={{ pathLength: 1 }}
        transition={{ duration: 0.5, delay: 0.2, ease: [0.65, 0, 0.35, 1] }}
      />
    </svg>
  );
}

/** StatusWord is the state's name in its tile's ink, leading a row's second line. */
export function StatusWord({ status, children }: { status: Status; children: ReactNode }) {
  return <span className={`font-medium transition-colors ${LOOK[status].ink}`}>{children}</span>;
}

/** How much of a request's time is left, 0–1, for its tile's ring. */
export function timeLeft(created: number, exp: number, nowMs: number) {
  const span = exp - created;
  return span > 0 ? (exp - nowMs / 1000) / span : 0;
}
