import { useRef, useState } from "react";

export function useDirtyClose(setOpen: (v: boolean) => void, state: unknown) {
  const [asking, setAsking] = useState(false);
  const base = useRef("");
  const current = JSON.stringify(state);
  return {
    asking,
    setAsking,
    mark: () => {
      base.current = current;
    },
    request: (value: boolean) => {
      if (value || current === base.current) setOpen(value);
      else setAsking(true);
    },
    discard: () => {
      setAsking(false);
      setOpen(false);
    },
  };
}
