import { useEffect, useEffectEvent } from "react";
import { useRoute, useRouter } from "@/lib/nav";

export function useNewQuery(open: () => void) {
  const route = useRoute();
  const router = useRouter();
  const handle = useEffectEvent(() => {
    open();
    void router.patch({ new: undefined });
  });
  const flag = route.query.new;
  useEffect(() => {
    if (flag !== undefined) handle();
  }, [flag]);
}
