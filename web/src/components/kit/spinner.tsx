import * as React from "react";

import { cn } from "@/lib/utils";

const duration = 300;
const easing = "cubic-bezier(0.4, 0, 0.2, 1)";

function frames(el: SVGSVGElement, swap: boolean): Keyframe[] | undefined {
  const button = el.parentElement;
  if (!button?.matches("[data-slot=button]") || !el.animate) return undefined;
  if (matchMedia("(prefers-reduced-motion: reduce)").matches) return undefined;
  if (swap)
    return [
      { opacity: 0, scale: 0.3 },
      { opacity: 1, scale: 1 },
    ];
  const gap = Number.parseFloat(getComputedStyle(button).columnGap) || 0;
  const room = Number.parseFloat(getComputedStyle(el).width) + gap;
  return [
    { opacity: 0, scale: 0.3, marginInlineEnd: `${-room}px` },
    { opacity: 1, scale: 1, marginInlineEnd: "0px" },
  ];
}

function Spinner({
  className,
  swap = false,
  ...props
}: React.ComponentProps<"svg"> & { swap?: boolean }) {
  const icon = React.useRef<SVGSVGElement>(null);
  const swapRef = React.useRef(swap);

  React.useLayoutEffect(() => {
    swapRef.current = swap;
  }, [swap]);

  React.useLayoutEffect(() => {
    const el = icon.current;
    if (!el) return;
    const enter = frames(el, swapRef.current);
    const run = enter ? el.animate(enter, { duration, easing }) : undefined;

    return () => {
      const steps = !swapRef.current ? frames(el, false) : undefined;
      if (!steps) return;
      const ghost = el.cloneNode(true) as SVGSVGElement;
      el.after(ghost);
      const [spin] = ghost.getAnimations();
      const [source] = el.getAnimations().filter((a) => a !== run);
      if (spin && source) spin.currentTime = source.currentTime;
      const back = ghost.animate(steps, { duration, easing, fill: "both" });
      const fold = () => {
        back.onfinish = () => ghost.remove();
        back.reverse();
      };
      if (run?.playState === "running") {
        back.currentTime = run.currentTime;
        back.onfinish = fold;
      } else {
        back.currentTime = duration;
        fold();
      }
    };
  }, []);

  return (
    <svg
      ref={icon}
      xmlns="http://www.w3.org/2000/svg"
      viewBox="0 0 24 24"
      fill="none"
      stroke="currentColor"
      strokeWidth="2"
      strokeLinecap="round"
      strokeLinejoin="round"
      role="status"
      aria-label="Loading"
      data-grow={swap ? undefined : ""}
      className={cn("size-4 animate-spin", className)}
      {...props}
    >
      <path d="M21 12a9 9 0 1 1-6.219-8.56" />
    </svg>
  );
}

export { Spinner };
