import { useState } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { Button } from "@/components/ui/button";
import { render } from "../../../test/render";
import RuntimePlanDialog from "./RuntimePlanDialog";

afterEach(() => {
  vi.unstubAllGlobals();
});

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

function Harness() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button onClick={() => setOpen(true)}>Open plan</Button>
      <RuntimePlanDialog enable open={open} onOpenChange={setOpen} />
    </>
  );
}

it("walks plan, blockers, apply and reopen through the shared plan dialog", async () => {
  const plans = [
    {
      blockers: [{ code: "prereq_docker", args: [] }],
      changes: [{ code: "memory", args: ["256 MB"] }],
      notes: [],
    },
    {
      blockers: [],
      changes: [{ code: "memory", args: ["256 MB"] }],
      notes: [{ code: "kernel_events", args: [] }],
    },
  ];
  const sent: string[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    if (input.method === "POST") sent.push(path);
    if (path.endsWith("/runtime/agent/plan"))
      return json(plans.length > 1 ? plans.shift() : plans[0]);
    if (path.endsWith("/runtime/agent/apply")) return json({ job_id: "job-1" });
    return json({ id: "job-1", status: "running", kind: "runtime", lines: [] });
  });
  await using screen = await render(<Harness />);
  const dialog = () => document.querySelector<HTMLElement>("[role=dialog]");

  await screen.getByRole("button", { name: "Open plan" }).click();
  await expect.poll(() => dialog()?.textContent).toContain("Docker is required.");
  expect(dialog()?.textContent).toContain("Limit the agent to 256 MB of memory");
  expect(screen.getByRole("button", { name: "Turn on" }).element().hasAttribute("disabled")).toBe(
    true,
  );

  await screen.getByRole("button", { name: "Cancel" }).click();
  await expect.poll(() => dialog()).toBeNull();

  await screen.getByRole("button", { name: "Open plan" }).click();
  await expect.poll(() => dialog()?.textContent).toContain("Events stay on this server.");
  expect(dialog()?.textContent).not.toContain("Docker is required.");
  const turnOn = screen.getByRole("button", { name: "Turn on" });
  await expect.poll(() => turnOn.element().hasAttribute("disabled")).toBe(false);
  await turnOn.click();
  await expect
    .poll(() => screen.getByRole("button", { name: "Close", exact: true }).first().query())
    .not.toBeNull();
  expect(screen.getByRole("button", { name: "Turn on" }).query()).toBeNull();
  expect(sent.filter((p) => p.endsWith("/apply"))).toHaveLength(1);

  await screen.getByRole("button", { name: "Close", exact: true }).first().click();
  await expect.poll(() => dialog()).toBeNull();
  await screen.getByRole("button", { name: "Open plan" }).click();
  await expect.poll(() => dialog()?.textContent).toContain("Limit the agent to 256 MB of memory");
  expect(screen.getByRole("button", { name: "Turn on" }).query()).not.toBeNull();
});
