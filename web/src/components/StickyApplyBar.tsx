import { useEffect, useRef, type ElementType } from "react";
import { InverseButton } from "@/components/kit/inverse-button";
import { useTranslation } from "react-i18next";
import { Dynamic } from "@/lib/dynamic";
import { CircleDot, ShieldCheck } from "lucide-react";
import { Spinner } from "@/components/kit/spinner";

type Props = {
  text: string;
  sub?: string;
  busy?: boolean;
  action?: string;
  discardLabel?: string;
  progress?: number;
  icon?: ElementType;
  actionIcon?: ElementType;
  onDiscard?: () => void;
  onApply?: () => void;
};
export default function StickyApplyBar({
  text,
  sub,
  busy,
  action,
  discardLabel,
  progress,
  icon = CircleDot,
  actionIcon = ShieldCheck,
  onDiscard,
  onApply,
}: Props) {
  const { t } = useTranslation();
  const bar = useRef<HTMLDivElement>(null);
  useEffect(() => {
    const el = bar.current;
    if (!el) return;
    const root = document.documentElement.style;
    let frame = 0;
    const place = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        const lift = window.innerHeight - el.getBoundingClientRect().top;
        root.setProperty(
          "--apply-bar",
          `${lift > 0 && lift < window.innerHeight ? Math.ceil(lift) : 0}px`,
        );
      });
    };
    place();
    const observer = new ResizeObserver(place);
    observer.observe(el);
    observer.observe(el.parentElement?.parentElement ?? document.body);
    el.addEventListener("animationend", place);
    window.addEventListener("resize", place);
    document.addEventListener("scroll", place, { capture: true, passive: true });
    return () => {
      cancelAnimationFrame(frame);
      observer.disconnect();
      el.removeEventListener("animationend", place);
      window.removeEventListener("resize", place);
      document.removeEventListener("scroll", place, { capture: true });
      root.removeProperty("--apply-bar");
    };
  }, []);
  return (
    <div className="pointer-events-none sticky bottom-[calc(1.5rem+var(--bottom-nav,0px))] z-20 flex justify-center">
      <div
        ref={bar}
        className="bg-primary text-primary-foreground animate-in slide-in-from-bottom-2 fade-in pointer-events-auto flex w-full max-w-[640px] flex-wrap items-center gap-3 rounded-xl py-2.5 pr-2.5 pl-4 shadow-2xl duration-200"
      >
        <Dynamic is={icon} className="size-4 shrink-0" />
        <div className="flex min-w-0 flex-1 flex-col gap-px">
          <span className="truncate text-sm font-medium">{text}</span>
          {sub && <span className="truncate text-xs opacity-70">{sub}</span>}
        </div>
        {progress !== undefined && (
          <div className="h-1 w-20 overflow-hidden rounded-full bg-primary-foreground/25">
            <div
              className="bg-primary-foreground h-full transition-[width] duration-1000 ease-linear"
              style={{ width: `${Math.round(progress * 100)}%` }}
            />
          </div>
        )}
        <InverseButton
          tone="outline"
          disabled={busy}
          onClick={() => {
            onDiscard?.();
          }}
        >
          {discardLabel ?? t("common.discard")}
        </InverseButton>
        <InverseButton
          disabled={busy}
          onClick={() => {
            onApply?.();
          }}
        >
          {busy ? <Spinner swap /> : <Dynamic is={actionIcon} />}
          {action ?? t("common.checkApply")}
        </InverseButton>
      </div>
    </div>
  );
}
