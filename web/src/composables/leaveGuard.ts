import { useEffect, useEffectEvent, useRef, useState } from "react";
import { useRouter as useTanRouter } from "@tanstack/react-router";
import { useEventListener } from "@/lib/hooks";
import { useRouter } from "@/lib/nav";

type Loc = { href: string; pathname: string; hash: string };

export function useLeaveGuard(unsaved: boolean, blockHash = false) {
  const router = useRouter();
  const tanRouter = useTanRouter();
  const [leaveTo, setLeaveTo] = useState<string | null>(null);
  const leaving = useRef(false);
  useEventListener(window, "beforeunload", (e: BeforeUnloadEvent) => {
    if (unsaved) e.preventDefault();
  });
  const guard = useEffectEvent((to: Loc, from: Omit<Loc, "href">) => {
    if (leaving.current || !unsaved) return false;
    if (to.pathname === from.pathname && !(blockHash && to.hash !== from.hash)) return false;
    setLeaveTo(to.href);
    return true;
  });
  useEffect(
    () =>
      tanRouter.history.block({
        blockerFn: ({ currentLocation, nextLocation }) => guard(nextLocation, currentLocation),
        enableBeforeUnload: false,
      }),
    [tanRouter],
  );
  function leave() {
    const to = leaveTo;
    setLeaveTo(null);
    if (!to) return;
    leaving.current = true;
    void router.push(to).finally(() => {
      leaving.current = false;
    });
  }
  return {
    leaveTo,
    leave,
    stay: () => {
      setLeaveTo(null);
    },
    pass: (to: string) => {
      leaving.current = true;
      void router.push(to).finally(() => {
        leaving.current = false;
      });
    },
  };
}
