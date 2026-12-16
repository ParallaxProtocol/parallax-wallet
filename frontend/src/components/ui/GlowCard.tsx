import type { ReactNode } from "react";
import { motion, type HTMLMotionProps } from "motion/react";

/**
 * GlowCard is the app's hero surface: a large card of frosted glass lit by
 * a soft glow from a top corner (the right, or the left), the brand's
 * violet, or amber when what it shows needs attention. Dormant, for what
 * isn't in use yet (a quantum-safe account not activated), it's unlit:
 * a faint neutral glow inside a dashed outline. `wash` lights it instead
 * from two corners across its whole face, in the Parallax logo's own
 * colours as its gradient runs (assets/logo.svg): green from the top left,
 * blue from the bottom right. The Overview's account card.
 */
export function GlowCard({
  tone,
  glowAt = "right",
  wash = false,
  className = "",
  children,
  ...rest
}: {
  tone?: "warn" | "critical" | "dormant" | null;
  glowAt?: "left" | "right" | "center";
  wash?: boolean;
  className?: string;
  children: ReactNode;
} & Omit<HTMLMotionProps<"section">, "children" | "className">) {
  const glow =
    tone === "warn"
      ? "radial-gradient(closest-side, color-mix(in oklab, var(--warn) 20%, transparent), transparent)"
      : tone === "critical"
        ? "radial-gradient(closest-side, color-mix(in oklab, var(--critical) 20%, transparent), transparent)"
        : tone === "dormant"
          ? "radial-gradient(closest-side, color-mix(in oklab, var(--muted-foreground) 10%, transparent), transparent)"
          : "radial-gradient(closest-side, color-mix(in oklab, var(--app-brand-mark) 22%, transparent), color-mix(in oklab, #5b5bf0 8%, transparent) 55%, transparent)";
  return (
    <motion.section
      className={`glass glow-card relative overflow-hidden p-6 ${tone === "dormant" ? "outline-1 -outline-offset-1 outline-border-strong outline-dashed" : ""} ${className}`}
      style={{ borderRadius: 24 }}
      {...rest}
    >
      {wash && !tone ? (
        <div
          aria-hidden
          className="pointer-events-none absolute inset-0"
          style={{
            background:
              "radial-gradient(120% 80% at 0% 0%, color-mix(in oklab, #00ff80 11%, transparent), transparent 60%), radial-gradient(90% 70% at 100% 100%, color-mix(in oklab, #0080ff 14%, transparent), transparent 60%)",
          }}
        />
      ) : (
        <div
          aria-hidden
          className={`pointer-events-none absolute -top-48 size-[34rem] ${
            glowAt === "left" ? "-left-32" : glowAt === "center" ? "left-1/2 -translate-x-1/2" : "-right-32"
          }`}
          style={{ background: glow }}
        />
      )}
      <div className="relative">{children}</div>
    </motion.section>
  );
}
