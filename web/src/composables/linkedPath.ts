import { createStore } from "@/lib/store";

interface Question {
  path: string;
  answer: (ok: boolean) => void;
}

export const linkedPaths = createStore<Question[]>([]);

export function confirmLinkedPath(path: string): Promise<boolean> {
  return new Promise((resolve) => {
    const same = linkedPaths.get().find((q) => q.path === path);
    if (same) {
      const { answer } = same;
      same.answer = (ok) => {
        answer(ok);
        resolve(ok);
      };
      return;
    }
    linkedPaths.set((list) => [...list, { path, answer: resolve }]);
  });
}

export function answerLinkedPath(ok: boolean) {
  const [first, ...rest] = linkedPaths.get();
  if (!first) return;
  linkedPaths.set(rest);
  first.answer(ok);
}

export function linkedPathOf(body: unknown): string {
  const p = body as { code?: string; errors?: { value?: unknown }[] } | null;
  const value = p?.code === "linked_path" ? p.errors?.[0]?.value : "";
  return typeof value === "string" ? value : "";
}
