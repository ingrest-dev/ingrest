import { createStore } from "@/lib/store";

interface Question {
  node: string;
  paths: string[];
  answer: (ok: boolean) => void;
}

export const linkedPaths = createStore<Question[]>([]);

export function confirmLinkedPaths(node: string, paths: string[]): Promise<boolean> {
  return new Promise((resolve) => {
    const same = linkedPaths
      .get()
      .find((q) => q.node === node && q.paths.join("\n") === paths.join("\n"));
    if (same) {
      const { answer } = same;
      same.answer = (ok) => {
        answer(ok);
        resolve(ok);
      };
      return;
    }
    linkedPaths.set((list) => [...list, { node, paths, answer: resolve }]);
  });
}

export function answerLinkedPath(ok: boolean) {
  const [first, ...rest] = linkedPaths.get();
  if (!first) return;
  linkedPaths.set(rest);
  first.answer(ok);
}

export function linkedPathsOf(body: unknown): string[] {
  const p = body as { code?: string; errors?: { value?: unknown }[] } | null;
  if (p?.code !== "linked_path") return [];
  return (p.errors ?? []).map((e) => e.value).filter((v) => typeof v === "string");
}
