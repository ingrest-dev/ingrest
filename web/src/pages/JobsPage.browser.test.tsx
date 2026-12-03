import { beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { JobItem } from "@/api/gen";
import { act, render } from "../../test/render";
import JobsPage from "./JobsPage";

const now = Date.now();
const job = (id: string, status: JobItem["status"], actor: string, progress = 0): JobItem => ({
  id,
  kind: "backup",
  target: "set:main",
  status,
  actor,
  progress,
  node_id: "local",
  created_at: new Date(now - 3_600_000).toISOString(),
  started_at: new Date(now - 3_590_000).toISOString(),
  finished_at: status === "running" ? undefined : new Date(now - 3_580_000).toISOString(),
});

const jobs = [
  job("j1", "succeeded", "admin"),
  job("j2", "running", "system", 40),
  job("j3", "failed", ""),
];

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const status = url.searchParams.get("status");
    const items = status ? jobs.filter((j) => j.status === status) : jobs;
    const body = url.pathname.endsWith("/jobs") ? { items } : { items: [], lines: [] };
    return new Response(JSON.stringify(body), {
      headers: { "Content-Type": "application/json" },
    });
  });
});

function valueSizes(root: HTMLElement) {
  return [...root.querySelectorAll("tbody tr")].map((row) =>
    [...row.querySelectorAll("td")].slice(1).flatMap((cell) => {
      const walker = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
      for (let n = walker.nextNode(); n; n = walker.nextNode())
        if (/[\p{L}\d]/u.test(n.textContent ?? ""))
          return [getComputedStyle(n.parentElement!).fontSize];
      return [];
    }),
  );
}

describe("JobsPage", () => {
  it("keeps every value after the job name at 12 px through filters", async () => {
    await using screen = await render(<JobsPage />, { path: "/jobs" });
    const root = screen.container;
    const check = async (rows: number) => {
      await vi.waitFor(() => expect(root.querySelectorAll("tbody tr")).toHaveLength(rows));
      for (const row of root.querySelectorAll("tbody tr")) {
        const cells = row.querySelectorAll("td");
        expect(cells[1]!.querySelector("[data-slot=badge][data-status]")).not.toBeNull();
        expect(cells[0]!.querySelector("span[class*=rounded-full]")).toBeNull();
      }
      for (const sizes of valueSizes(root)) {
        expect(sizes.length).toBeGreaterThanOrEqual(3);
        expect(new Set(sizes)).toEqual(new Set(["12px"]));
      }
    };
    await check(3);
    const tab = (name: string) =>
      [...root.querySelectorAll<HTMLElement>("[role=tab]")].find((t) => t.textContent === name)!;
    await act(() => tab("Running").click());
    await check(1);
    await act(() => tab("Failed").click());
    await check(1);
    await act(() => tab("All").click());
    await check(3);
  });
});
