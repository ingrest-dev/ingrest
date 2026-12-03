import { useEffect, useRef } from "react";

const field =
  "input:not([type=hidden]):not(:disabled), textarea:not(:disabled), select:not(:disabled), [role=combobox]:not([aria-disabled=true])";

export function useViewFocus<T extends HTMLElement>(active = true) {
  const ref = useRef<T>(null);
  useEffect(() => {
    if (!active) return;
    const frame = { id: 0 };
    frame.id = requestAnimationFrame(() => {
      frame.id = requestAnimationFrame(() => {
        const root = ref.current;
        if (!root) return;
        const focused = document.activeElement;
        if (focused && focused !== document.body && focused !== root.closest("[role=dialog]"))
          return;
        root.querySelector<HTMLElement>(field)?.focus();
      });
    });
    return () => cancelAnimationFrame(frame.id);
  }, [active]);
  return ref;
}
