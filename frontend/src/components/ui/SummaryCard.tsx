import { AnimatePresence, motion } from "motion/react";
import type { LucideIcon } from "lucide-react";
import { formatInt } from "../../lib/format";
import { ActivitySpinner } from "./ActivitySpinner";
import { Counter } from "./Counter";
import { IconTile } from "./IconTile";

/**
 * SummaryCard is one of a page's lists (the Payments page's, the
 * Overview's glance at the month), as a smart list atop Reminders: its tile, how many it holds, gliding as that changes, its
 * name and what it comes to. It's the list's tab: chosen, it's ringed in
 * its colour. What it counts under way (moving), its symbol turns and its
 * tile pulses.
 */
export function SummaryCard({
  active,
  onClick,
  color,
  icon,
  count,
  label,
  line,
  dot,
  counting,
  figure,
  moving,
}: {
  /** Whether it's the list shown, when it's one of a page's tabs; unset for a card that takes somewhere. */
  active?: boolean;
  onClick: () => void;
  color: string;
  icon: LucideIcon;
  count: number;
  label: string;
  line: string;
  /** Something in it not seen yet: a request paid since the page was last open. */
  dot?: boolean;
  /** Its count isn't known yet: a spinner in its place. */
  counting?: boolean;
  /** What it shows large in its count's place: an amount. */
  figure?: string;
  /** What it counts is under way: its symbol turns and its tile pulses, as a waiting row's StatusTile. */
  moving?: boolean;
}) {
  return (
    <motion.button
      type="button"
      // A tab when it's one of a list's (active given); else a button that takes somewhere
      role={active === undefined ? undefined : "tab"}
      aria-selected={active}
      onClick={onClick}
      whileTap={{ scale: 0.98 }}
      className="flex flex-col gap-2.5 rounded-2xl border border-panel-edge bg-surface p-3.5 text-left shadow-[var(--shadow-panel)] transition-[border-color,box-shadow] duration-200 hover:bg-hover"
      style={
        active
          ? {
              borderColor: `color-mix(in oklab, ${color}, transparent 45%)`,
              boxShadow: `0 0 0 3px color-mix(in oklab, ${color}, transparent 82%), var(--shadow-panel)`,
            }
          : undefined
      }
    >
      <span className="flex items-center justify-between">
        <span className="relative">
          {moving && (
            <span
              aria-hidden
              className="status-pulse absolute inset-0 rounded-[8px] border-2"
              style={{ borderColor: color }}
            />
          )}
          <IconTile
            icon={icon}
            color={color}
            className="relative"
            iconClassName={moving ? "animate-spin [animation-duration:1.4s]" : ""}
          />
          <AnimatePresence>
            {dot && (
              <motion.span
                className="absolute -top-1 -right-1 size-2.5 rounded-full bg-info ring-2 ring-surface"
                initial={{ scale: 0 }}
                animate={{ scale: 1 }}
                exit={{ scale: 0 }}
              />
            )}
          </AnimatePresence>
        </span>
        {counting ? (
          <ActivitySpinner size={16} />
        ) : figure !== undefined ? (
          <span className="text-2xl font-bold tabular-nums">{figure}</span>
        ) : (
          <Counter value={count} format={(v) => formatInt(Math.round(v))} className="text-2xl font-bold" />
        )}
      </span>
      <span className="flex flex-col">
        <span className="text-sm font-medium text-muted-foreground">{label}</span>
        <span className="truncate text-sm text-muted-foreground tabular-nums">{line}</span>
      </span>
    </motion.button>
  );
}
