import { useId, useState, type ReactNode } from "react";
import { ChevronRight } from "lucide-react";
import { useT } from "../../i18n";

/**
 * TechnicalDetails keeps what most people never need (gas, nonces,
 * derivation paths) behind a "Technical details" disclosure, closed until
 * opened, so the main path speaks plainly (B14). Given open and onToggle,
 * the caller keeps whether it's open, to show more elsewhere with it.
 */
export function TechnicalDetails({
  children,
  open: shown,
  onToggle,
  className = "",
}: {
  children?: ReactNode;
  open?: boolean;
  onToggle?: (open: boolean) => void;
  className?: string;
}) {
  const t = useT();
  const [own, setOwn] = useState(false);
  const open = shown ?? own;
  const id = useId();
  const toggle = () => {
    setOwn(!open);
    onToggle?.(!open);
  };
  return (
    <div className={`flex flex-col gap-2 ${className}`}>
      <button
        type="button"
        aria-expanded={open}
        aria-controls={children ? id : undefined}
        onClick={toggle}
        className="inline-flex items-center gap-1 self-start rounded text-sm text-muted-foreground transition-colors hover:text-foreground"
      >
        <ChevronRight aria-hidden className={`size-3.5 transition-transform ${open ? "rotate-90" : ""}`} />
        {t("common.technicalDetails")}
      </button>
      {open && children && <div id={id}>{children}</div>}
    </div>
  );
}
