import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { act, render } from "../../../test/render";
import { Toaster } from "@/components/ui/toast";
import PanelUpdateDialog from "./PanelUpdateDialog";
import { panelRun, resetPanelRun, trackPanel } from "./panelUpdate";

let version = "0.2.6";
let status = "running";
let up = true;
let startedAt = "2026-12-22T19:00:00Z";
let older = false;
let systemReads = 0;

beforeEach(() => {
  version = "0.2.6";
  status = "running";
  up = true;
  startedAt = "2026-12-22T19:00:00Z";
  older = false;
  systemReads = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    if (!up) throw new TypeError("Failed to fetch");
    const path = new URL(input.url).pathname;
    if (path.endsWith("/panel/system")) systemReads++;
    const body = path.endsWith("/panel/update")
      ? { current: version, started_at: older ? undefined : startedAt }
      : path.endsWith("/panel/system")
        ? { version, started_at: startedAt }
        : path.endsWith("/logs")
          ? { items: [{ seq: 1, at: "2026-12-22T20:00:00Z", line: "downloading ingrest" }] }
          : { id: "job-1", kind: "panel.update", status, created_at: "2026-12-22T20:00:00Z" };
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
});

afterEach(() => {
  resetPanelRun();
  vi.unstubAllGlobals();
});

const text = () => document.querySelector("[role=dialog]")?.textContent ?? "";
const states = () =>
  [...document.querySelectorAll("[role=dialog] li")].map((li) => li.getAttribute("data-state"));

it("follows the update through the lost connection and offers a reload", async () => {
  await using _screen = await render(<PanelUpdateDialog />);
  expect(text()).toBe("");
  await act(() => trackPanel({ from: "0.2.6", to: "0.2.7", jobId: "job-1", rollback: false }));
  await vi.waitFor(() => expect(text()).toContain("downloading ingrest"));
  expect(states()).toEqual(["active", "waiting"]);

  status = "succeeded";
  await vi.waitFor(() => expect(states()).toEqual(["done", "active"]));
  up = false;
  expect(text()).toContain("drops for a few seconds");
  await vi.waitFor(() => expect(panelRun.get()?.misses).toBeGreaterThan(0));
  expect(states()).toEqual(["done", "active"]);

  version = "0.2.7";
  up = true;
  await vi.waitFor(() => expect(text()).toContain("Ingrest 0.2.7 is running"));
  expect(states()).toEqual(["done", "done"]);
  const buttons = [...document.querySelectorAll("[role=dialog] button")].map((b) => b.textContent);
  expect(buttons).toContain("Reload");
});

it("hides without stopping and opens again on the same run", async () => {
  await using screen = await render(<PanelUpdateDialog />);
  const run = { from: "0.2.6", to: "0.2.7", jobId: "job-1", rollback: false };
  await act(() => trackPanel(run));
  await screen.getByRole("button", { name: "Hide" }).click();
  await vi.waitFor(() => expect(text()).toBe(""));
  expect(panelRun.get()?.phase).toBe("prepare");
  await act(() => trackPanel(run));
  await vi.waitFor(() => expect(text()).toContain("Updating to Ingrest 0.2.7"));
});

it("shows why the update did not install", async () => {
  status = "failed";
  await using _screen = await render(<PanelUpdateDialog />);
  await act(() => trackPanel({ from: "0.2.6", to: "0.2.7", jobId: "job-1", rollback: false }));
  await vi.waitFor(() => expect(text()).toContain("The update did not install"));
  expect(text()).toContain("The panel runs 0.2.6.");
});

it.each([false, true])("tells that the old version came back, older node: %s", async (node) => {
  older = node;
  await using _screen = await render(<PanelUpdateDialog />);
  await act(() => trackPanel({ from: "0.2.6", to: "0.2.7", jobId: "job-1", rollback: false }));
  await vi.waitFor(() => expect(panelRun.get()?.startedAt).toBe(startedAt));
  status = "succeeded";
  await vi.waitFor(() => expect(states()).toEqual(["done", "active"]));
  startedAt = "2026-12-22T19:10:00Z";
  status = "failed";
  await vi.waitFor(() => expect(text()).toContain("the server returned to 0.2.6"));
  expect(states()).toEqual(["done", "failed"]);
  expect(systemReads > 0).toBe(node);
});

it("closes when the job log of a failed update opens", async () => {
  status = "failed";
  await using screen = await render(<PanelUpdateDialog />);
  await act(() => trackPanel({ from: "0.2.6", to: "0.2.7", jobId: "job-1", rollback: false }));
  await vi.waitFor(() => expect(text()).toContain("The update did not install"));
  await screen.getByRole("link", { name: "Job log" }).click();
  await vi.waitFor(() => expect(text()).toBe(""));
  expect(panelRun.get()).toBeNull();
});

it("reports a failure even when the window is hidden", async () => {
  await using screen = await render(
    <>
      <PanelUpdateDialog />
      <Toaster />
    </>,
  );
  await act(() => trackPanel({ from: "0.2.6", to: "0.2.7", jobId: "job-1", rollback: false }));
  await screen.getByRole("button", { name: "Hide" }).click();
  status = "failed";
  await vi.waitFor(() =>
    expect(document.body.textContent).toContain(
      "The update did not install: The panel runs 0.2.6.",
    ),
  );
  expect(panelRun.get()).toBeNull();
});
