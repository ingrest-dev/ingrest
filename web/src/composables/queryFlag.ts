import { useRoute, useRouter } from "@/lib/nav";

export function useQueryFlag(key: string) {
  const route = useRoute();
  const router = useRouter();
  const set = (v: boolean) => void router.patch({ [key]: v ? "1" : undefined });
  return [route.query[key] === "1", set] as const;
}
