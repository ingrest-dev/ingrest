import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { act, render } from "../../test/render";
import { startRealtime, stopRealtime } from "@/composables/realtime";
import MetricsPage from "./MetricsPage";

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket | null = null;
  readyState = 0;
  subs = new Map<string, string>();
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  onclose: ((e: { code: number }) => void) | null = null;
  constructor() {
    FakeSocket.last = this;
  }
  send(raw: string) {
    const msg = JSON.parse(raw) as { op: string; id?: string; topic?: string };
    if (msg.op === "sub") this.subs.set(msg.topic!, msg.id!);
  }
  close() {}
  open() {
    this.readyState = 1;
    this.onopen?.();
  }
  emit(topic: string, data: unknown) {
    this.onmessage?.({ data: JSON.stringify({ id: this.subs.get(topic), type: "stats", data }) });
  }
}

const FROM = 1_000_000;
const STEP = 60;
const points = (f: (i: number) => number) =>
  Array.from({ length: 11 }, (_, i) => [FROM + i * STEP, f(i), f(i) + 1]);

const metrics = {
  range: "1h",
  from: FROM,
  to: FROM + 10 * STEP,
  step: STEP,
  interval: 10,
  cpus: 2,
  sample: {
    at: "2026-11-19T00:00:00Z",
    cpu: 42,
    load1: 0.5,
    load5: 0.4,
    load15: 0.3,
    mem_used: 1024 ** 3,
    mem_total: 2 * 1024 ** 3,
    mem_cache: 0,
    swap_used: 0,
    swap_total: 0,
    net_rx: 0,
    net_tx: 0,
    disk_read: 0,
    disk_write: 0,
    http_req: 3,
    http_5xx: 0,
    iowait: 0,
    conntrack: 0,
    conntrack_max: 0,
  },
  series: [
    { name: "host.cpu", points: points((i) => 10 + i) },
    { name: "host.cpu.iowait", points: points(() => 1) },
  ],
  mounts: [
    {
      path: "/",
      fstype: "xfs",
      device: "/dev/vda1",
      used: 92e9,
      free: 8e9,
      total: 100e9,
      days: 400,
    },
    { path: "/data", fstype: "ext4", device: "/dev/vdb1", used: 10e9, free: 90e9, total: 100e9 },
  ],
};

const rules = [
  { id: "r1", enabled: true, kind: "metric", params: { metric: "cpu", op: ">", threshold: 85 } },
];

const procs = (shift = 0) =>
  Array.from({ length: 10 }, (_, i) => ({
    pid: 100 + i,
    name: `proc-${String.fromCharCode(106 - i)}`,
    cmd: `/usr/bin/proc-${i} --flag`,
    user: i % 2 ? "root" : "www-data",
    cpu: ((i + shift) % 10) + 1,
    memory: (10 - i) * 1e6,
  }));

beforeEach(() => {
  FakeSocket.last = null;
  vi.stubGlobal("WebSocket", FakeSocket);
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/metrics") return Response.json(metrics);
    if (path === "/alerts") return Response.json({ rules, firing: [], recent: [] });
    return Response.json({}, { status: 404 });
  });
});
afterEach(() => {
  stopRealtime();
  vi.unstubAllGlobals();
});

async function open() {
  await page.viewport(1440, 900);
  startRealtime();
  const screen = await render(<MetricsPage />);
  await vi.waitFor(() => expect(FakeSocket.last).not.toBeNull());
  await act(() => FakeSocket.last!.open());
  return screen;
}

const cpuCard = () => document.querySelectorAll<HTMLElement>("[data-slot=metric-card]")[0]!;
const text = (el: Element | null | undefined) => el?.textContent?.replace(/\s+/g, " ").trim();

it("shows the CPU card stats, live values in the legend and the point under the pointer", async () => {
  await using screen = await open();
  await expect.poll(() => document.querySelectorAll("[data-slot=metric-card]").length).toBe(6);
  await expect.element(screen.getByText("alert at 85%")).toBeVisible();
  const card = cpuCard();
  const stat = (label: string) =>
    text([...card.querySelectorAll("dt")].find((d) => d.textContent === label)?.nextElementSibling);
  expect(stat("Average")).toBe("15%");
  expect(stat("Peak")).toBe("21%");
  expect(stat("Alert threshold")).toBe("85%");
  const value = () => text(card.querySelector("[data-slot=metric-value]"));
  const when = () => text(card.querySelector("[data-slot=metric-when]"));
  const legend = () =>
    [...card.querySelectorAll("[data-slot=metric-legend]")].map((l) =>
      [...l.children]
        .map((c) => c.textContent)
        .filter(Boolean)
        .join(" "),
    );
  expect(value()).toBe("42");
  expect(legend()).toEqual(["busy 42", "iowait 0"]);
  expect(when()).toBe("");

  const chart = card.querySelector<HTMLElement>(".touch-none")!;
  await userEvent.hover(chart);
  await expect.poll(value).toBe("15");
  expect(legend()).toEqual(["busy 15", "iowait 1"]);
  expect(when()).not.toBe("");
  expect(document.querySelector(".bg-popover")).toBeNull();

  await userEvent.unhover(chart);
  await expect.poll(value).toBe("42");
  expect(legend()).toEqual(["busy 42", "iowait 0"]);
  expect(when()).toBe("");
});

it("sorts processes by the column headers and folds the list past eight rows", async () => {
  await using screen = await open();
  const names = () =>
    [...document.querySelectorAll("[data-slot=process-row]")].map(
      (r) => r.querySelector("td span")?.textContent,
    );
  const sorted = () =>
    [...document.querySelectorAll("th")]
      .filter((h) => h.getAttribute("aria-sort") !== "none")
      .map((h) => `${h.textContent}:${h.getAttribute("aria-sort")}`);
  await act(() => FakeSocket.last!.emit("processes", procs()));
  await expect.poll(() => names().length).toBe(8);
  expect(names()[0]).toBe("proc-a");
  expect(sorted()).toEqual(["CPU:descending"]);
  expect(document.querySelector("[data-slot=process-row] [title]")?.textContent).toBe(
    "/usr/bin/proc-9 --flag",
  );

  await screen.getByRole("button", { name: "Show all 10" }).click();
  await expect.poll(() => names().length).toBe(10);

  await screen.getByRole("button", { name: "Memory" }).click();
  await expect.poll(() => names()[0]).toBe("proc-j");
  expect(names()).toHaveLength(10);
  expect(sorted()).toEqual(["Memory:descending"]);

  await screen.getByRole("button", { name: "Process" }).click();
  await expect.poll(() => names()[0]).toBe("proc-a");
  expect(names().at(-1)).toBe("proc-j");
  expect(sorted()).toEqual(["Process:ascending"]);

  await screen.getByRole("button", { name: "PID" }).click();
  await expect.poll(() => names()[0]).toBe("proc-j");
  expect(sorted()).toEqual(["PID:ascending"]);

  await screen.getByRole("button", { name: "CPU" }).click();
  await expect.poll(() => names()[0]).toBe("proc-a");
  await act(() => FakeSocket.last!.emit("processes", procs(5)));
  await expect.poll(() => names()[0]).toBe("proc-f");
  expect(names()).toHaveLength(10);
  expect(sorted()).toEqual(["CPU:descending"]);

  await screen.getByRole("button", { name: "Collapse" }).click();
  await expect.poll(() => names().length).toBe(8);
  expect(names()[0]).toBe("proc-f");
});
