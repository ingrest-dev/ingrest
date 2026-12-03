import * as React from "react";

const query = "(max-width: 639.98px)";

let mql: MediaQueryList | undefined;

function media() {
  return (mql ??= window.matchMedia(query));
}

function subscribe(change: () => void) {
  const m = media();
  m.addEventListener("change", change);
  return () => m.removeEventListener("change", change);
}

export function usePhone() {
  return React.useSyncExternalStore(
    subscribe,
    () => media().matches,
    () => false,
  );
}

export function useOverlayRoot<D>(
  open: boolean | undefined,
  defaultOpen: boolean | undefined,
  onOpenChange: ((open: boolean, details: D) => void) | undefined,
) {
  const now = usePhone();
  const [inner, setInner] = React.useState(defaultOpen ?? false);
  const shown = open ?? inner;
  const [phone, setPhone] = React.useState(now);
  if (!shown && phone !== now) setPhone(now);
  const change = (next: boolean, details: D) => {
    if (open === undefined) setInner(next);
    onOpenChange?.(next, details);
  };
  return { phone, open: shown, onOpenChange: change };
}

export const PhoneOverlay = React.createContext(false);
