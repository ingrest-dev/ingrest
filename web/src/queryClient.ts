import { QueryClient } from "@tanstack/react-query";
import { needsSudo } from "@/composables/sudo";

export const retryQuery = (count: number, err: unknown) => count < 1 && !needsSudo(err);

export const queryClient = new QueryClient({
  defaultOptions: {
    queries: { retry: retryQuery, refetchOnWindowFocus: false, staleTime: 20_000 },
  },
});
