import { useEffect, useEffectEvent, useState, type RefObject } from "react";

export function useIntervalFn(fn: () => void, ms: number, enabled = true) {
  const tick = useEffectEvent(fn);
  useEffect(() => {
    if (!enabled) return;
    const id = setInterval(() => tick(), ms);
    return () => clearInterval(id);
  }, [ms, enabled]);
}

export function useEventListener<K extends keyof WindowEventMap>(
  target: Window | Document | HTMLElement | null | undefined,
  event: K,
  fn: (e: WindowEventMap[K]) => void,
  options?: AddEventListenerOptions,
) {
  const handle = useEffectEvent(fn);
  const capture = options?.capture;
  const passive = options?.passive;
  const once = options?.once;
  useEffect(() => {
    if (!target) return;
    const listener = (e: Event) => handle(e as WindowEventMap[K]);
    const opts = { capture, passive, once };
    target.addEventListener(event, listener, opts);
    return () => target.removeEventListener(event, listener, opts);
  }, [target, event, capture, passive, once]);
}

export function useDebounced<T>(value: T, ms: number): T {
  const [debounced, setDebounced] = useState(value);
  useEffect(() => {
    const id = setTimeout(() => setDebounced(value), ms);
    return () => clearTimeout(id);
  }, [value, ms]);
  return debounced;
}

export function useElementSize(ref: RefObject<HTMLElement | null>) {
  const [size, setSize] = useState({ width: 0, height: 0 });
  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    const observer = new ResizeObserver(([entry]) => {
      const box = entry.contentBoxSize?.[0];
      setSize({
        width: box ? box.inlineSize : entry.contentRect.width,
        height: box ? box.blockSize : entry.contentRect.height,
      });
    });
    observer.observe(el);
    return () => observer.disconnect();
  }, [ref]);
  return size;
}

export function useNow(ms = 1000) {
  const [now, setNow] = useState(() => Date.now());
  useIntervalFn(() => setNow(Date.now()), ms);
  return now;
}

export function useNowUntil(until: number, ms = 1000) {
  const [now, setNow] = useState(() => Date.now());
  useIntervalFn(() => setNow(Date.now()), ms, until > now);
  return now;
}

export function nextTick(): Promise<void> {
  return new Promise((resolve) => requestAnimationFrame(() => resolve()));
}

export function useOrderWhileOpen<T>(
  items: readonly T[],
  key: (item: T) => string,
  open: boolean,
): T[] {
  const [order, setOrder] = useState<string[] | null>(null);
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    setOrder(open ? items.map(key) : null);
  }
  return open && order ? keepOrder(items, key, order) : [...items];
}

export function keepOrder<T>(
  items: readonly T[],
  key: (item: T) => string,
  order: readonly string[],
): T[] {
  const rank = new Map(order.map((k, i) => [k, i]));
  return [...items].sort((a, b) => (rank.get(key(a)) ?? Infinity) - (rank.get(key(b)) ?? Infinity));
}
