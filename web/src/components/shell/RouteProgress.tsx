import { useEffect, useEffectEvent, useRef, useState } from "react";
import { cn } from "@/lib/utils";
import { useLoading } from "@/composables/navigation";

const SHOW_DELAY = 120;
const MIN_VISIBLE = 400;

export default function RouteProgress() {
  const loading = useLoading();
  const [width, setWidth] = useState(0);
  const [visible, setVisible] = useState(false);
  const timers = useRef<{
    show?: ReturnType<typeof setTimeout>;
    trickle?: ReturnType<typeof setInterval>;
    hide?: ReturnType<typeof setTimeout>;
  }>({});
  const shown = useRef(false);
  const shownAt = useRef(0);

  function clear() {
    clearTimeout(timers.current.show);
    clearInterval(timers.current.trickle);
    clearTimeout(timers.current.hide);
  }

  function start() {
    clear();
    timers.current.show = setTimeout(() => {
      shown.current = true;
      shownAt.current = performance.now();
      setVisible(true);
      setWidth(25);
      timers.current.trickle = setInterval(() => {
        setWidth((w) => Math.min(90, w + (90 - w) * 0.12));
      }, 200);
    }, SHOW_DELAY);
  }

  function done() {
    clear();
    if (!shown.current) return;
    const wait = Math.max(0, MIN_VISIBLE - (performance.now() - shownAt.current));
    timers.current.hide = setTimeout(() => {
      setWidth(100);
      timers.current.hide = setTimeout(() => {
        shown.current = false;
        setVisible(false);
        setWidth(0);
      }, 260);
    }, wait);
  }

  const prev = useRef(loading);
  const onLoading = useEffectEvent((v: boolean) => (v ? start() : done()));
  useEffect(() => {
    if (prev.current === loading) return;
    prev.current = loading;
    onLoading(loading);
  }, [loading]);
  const onUnmount = useEffectEvent(() => clear());
  useEffect(() => () => onUnmount(), []);

  return (
    <div aria-hidden="true" className="pointer-events-none fixed inset-x-0 top-0 z-[100] h-0.5">
      <div
        className={cn(
          "bg-foreground/70 h-full rounded-r-full transition-[width,opacity] duration-200 ease-out",
          visible ? "opacity-100" : "opacity-0",
        )}
        style={{ width: `${width}%` }}
      />
    </div>
  );
}
