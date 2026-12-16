import { Children, createContext, useContext, type ReactNode } from "react";
import { motion } from "motion/react";
import { ChevronRight, type LucideIcon } from "lucide-react";
import { SPRING, STAGGER } from "../../lib/motion";
import { IconTile, TILE } from "./IconTile";

/** The ink each tone's symbol is drawn in, as a Notice's. */
const INK = {
  good: "text-good-ink",
  info: "text-info-ink",
  warn: "text-warn-ink",
  critical: "text-critical-ink",
} as const;

/** Each tone's colour, as a banner's tile and tint take it. */
const COLOR = {
  good: TILE.green,
  info: TILE.blue,
  warn: TILE.orange,
  critical: TILE.red,
} as const;

/** Set inside Banners: the CardRows in it are drawn as banners. */
const BannerContext = createContext(false);

/**
 * Banners holds a page's banners, under the card they're about: the
 * CardRows put in it are each drawn as a banner of its own (its symbol on
 * a tile of the tone's colour, the banner tinted with it) rather than
 * across a card's foot, so the same rows serve either. Nothing when it
 * holds none.
 */
export function Banners({ className = "", children }: { className?: string; children: ReactNode }) {
  const rows = Children.toArray(children);
  if (rows.length === 0) return null;
  return (
    <BannerContext.Provider value={true}>
      <div className={`flex flex-col gap-2.5 empty:hidden ${className}`}>{rows}</div>
    </BannerContext.Provider>
  );
}

/**
 * CardRows holds a GlowCard's CardRows, across the card's foot: out to its
 * edges and down to its bottom, past the card's padding. Nothing when it
 * holds none.
 */
export function CardRows({ className = "", children }: { className?: string; children: ReactNode }) {
  // Keyed by toArray, and without what was left out (false, null)
  const rows = Children.toArray(children);
  if (rows.length === 0) return null;
  // Hidden while its rows render nothing (a device's status once it's ready)
  return <div className={`-mx-6 -mb-6 flex flex-col empty:hidden ${className}`}>{rows}</div>;
}

/**
 * CardRow is a row across a GlowCard's foot, as the "Finish setting up" row
 * atop a Mac's System Settings: its symbol in the tone's colour, the title
 * over a muted line (or the line alone), and at its end a chevron, the
 * whole row the button (`onClick`), or `action`, a flat capsule for what
 * is done in place, or nothing. Flat, under a hairline across the card, as
 * it sits on the card's glass. What the page has to say goes here, on the
 * card it is about, rather than in a notice of its own. `inPanel`, it is a
 * row of a Rows panel instead, padded as its rows and parted by its lines.
 */
export function CardRow({
  tone,
  icon: Icon,
  title,
  desc,
  detail,
  inPanel,
  ...end
}: {
  tone: keyof typeof INK;
  icon: LucideIcon;
  title?: ReactNode;
  desc: ReactNode;
  /** What went wrong, as it was said: small, under the line, to copy into a report. */
  detail?: string | null;
  inPanel?: boolean;
} & ({ action?: ReactNode } | { label: string; onClick: () => void })) {
  const banner = useContext(BannerContext);
  if (banner) return <BannerRow tone={tone} icon={Icon} title={title} desc={desc} detail={detail} {...end} />;
  const body = (
    <>
      <Icon className={`size-6 shrink-0 ${INK[tone]}`} strokeWidth={1.75} aria-hidden />
      <span className="flex min-w-0 flex-1 flex-col gap-0.5">
        {title && <span className="font-medium">{title}</span>}
        <span className={title ? "text-sm text-muted-foreground" : ""}>{desc}</span>
        {detail && <span className="selectable mt-0.5 font-mono text-xs break-words text-faint">{detail}</span>}
      </span>
    </>
  );
  const row = `flex items-center gap-3.5 text-left ${inPanel ? "min-h-14 px-4 py-3" : "border-t border-border px-6 py-4"}`;
  if (!("onClick" in end)) {
    return (
      <motion.div variants={STAGGER.item} className={row} role={tone === "critical" ? "alert" : "status"}>
        {body}
        {end.action}
      </motion.div>
    );
  }
  return (
    <motion.button
      type="button"
      variants={STAGGER.item}
      onClick={end.onClick}
      aria-label={end.label}
      className={`${row} transition-colors hover:bg-hover focus-visible:-outline-offset-2`}
    >
      {body}
      <ChevronRight className="size-4 shrink-0 text-faint" strokeWidth={2.5} />
    </motion.button>
  );
}

/** BannerRow is a CardRow drawn as a banner of its own (Banners). */
function BannerRow({
  tone,
  icon,
  title,
  desc,
  detail,
  ...end
}: {
  tone: keyof typeof INK;
  icon: LucideIcon;
  title?: ReactNode;
  desc: ReactNode;
  detail?: string | null;
} & ({ action?: ReactNode } | { label: string; onClick: () => void })) {
  const color = COLOR[tone];
  // One line where there's room: the title, then what it's about after a dot
  const body = (
    <>
      <IconTile icon={icon} color={color} />
      <span className="flex min-w-0 flex-1 flex-col gap-0.5 text-sm">
        <span>
          {title && <span className="font-semibold">{title}</span>}
          {title && <span className="text-muted-foreground"> · </span>}
          <span className={title ? "text-muted-foreground" : ""}>{desc}</span>
        </span>
        {detail && <span className="selectable font-mono text-xs break-words text-faint">{detail}</span>}
      </span>
    </>
  );
  const className = "flex items-center gap-3 rounded-2xl border px-3.5 py-2.5 text-left";
  const style = {
    background: `color-mix(in oklab, ${color}, transparent 91%)`,
    borderColor: `color-mix(in oklab, ${color}, transparent 72%)`,
  };
  const arrive = { initial: { opacity: 0, y: -6 }, animate: { opacity: 1, y: 0 }, transition: SPRING };
  if (!("onClick" in end)) {
    return (
      <motion.div {...arrive} className={className} style={style} role={tone === "critical" ? "alert" : "status"}>
        {body}
        {end.action && <span className="banner-actions flex shrink-0">{end.action}</span>}
      </motion.div>
    );
  }
  return (
    <motion.button
      type="button"
      {...arrive}
      onClick={end.onClick}
      aria-label={end.label}
      className={`${className} transition-[filter] hover:brightness-110 focus-visible:-outline-offset-2`}
      style={style}
    >
      {body}
      <ChevronRight className="size-4 shrink-0 text-faint" strokeWidth={2.5} />
    </motion.button>
  );
}
