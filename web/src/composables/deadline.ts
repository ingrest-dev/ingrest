import { useEffect, useEffectEvent, useState } from "react";

function secondsUntil(deadline: string | undefined, now: number) {
  return deadline ? Math.max(0, Math.ceil((Date.parse(deadline) - now) / 1000)) : 0;
}

export function useDeadline(deadline: string | undefined, onExpire?: () => void) {
  const [now, setNow] = useState(() => Date.now());
  const expire = useEffectEvent(() => onExpire?.());
  useEffect(() => {
    if (!deadline) return;
    let before = -1;
    const tick = () => {
      const at = Date.now();
      const left = secondsUntil(deadline, at);
      setNow(at);
      if (before > 0 && left === 0) expire();
      before = left;
    };
    tick();
    const id = setInterval(tick, 1000);
    return () => clearInterval(id);
  }, [deadline]);
  return secondsUntil(deadline, now);
}
