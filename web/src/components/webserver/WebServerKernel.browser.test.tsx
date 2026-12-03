import { afterEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import type { EdgeDenial, EdgeKernel } from "@/api/gen";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import { render } from "../../../test/render";
import WebServerKernel from "./WebServerKernel";

afterEach(() => vi.unstubAllGlobals());

const SITE_ID = "01960000-0000-7000-8000-0000000000a1";

function serve(state: { kernel: EdgeKernel; denials: EdgeDenial[]; locked?: boolean }) {
  const puts: unknown[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/webserver/kernel" && input.method === "PUT") {
      if (state.locked)
        return Response.json({ status: 403, code: "sudo_required" }, { status: 403 });
      const body = (await input.json()) as { off?: boolean };
      puts.push(body);
      state.kernel = { ...state.kernel, state: body.off ? "off" : "active" };
      return Response.json(state.kernel);
    }
    if (path === "/webserver/kernel") return Response.json(state.kernel);
    if (path === "/webserver/kernel/denials") return Response.json({ items: state.denials });
    if (path === "/sites") return Response.json({ items: [{ id: SITE_ID, name: "blog" }] });
    return Response.json({}, { status: 404 });
  });
  return puts;
}

const denial: EdgeDenial = {
  path: "/srv/sites/blog/data/secret.txt",
  site: "blog",
  operation: "open",
  mask: "r",
  profile: "ingrest-edge-worker",
  command: "nginx",
  class: "read",
  count: 3,
  first: "2026-12-01T10:00:00Z",
  last: "2026-12-01T10:05:00Z",
};

it("warns where the rules cannot run and keeps the switch locked", async () => {
  serve({
    kernel: { state: "unavailable", reason: "the panel runs in a container (lxc)", denials: false },
    denials: [],
  });
  await using screen = await render(<WebServerKernel />);
  await expect
    .element(
      screen.getByText("Kernel rules are not applied on this server; sites work without them"),
    )
    .toBeVisible();
  await expect.element(screen.getByText("the panel runs in a container (lxc)")).toBeVisible();
  await expect
    .element(screen.getByRole("switch", { name: "Kernel rules (AppArmor)" }))
    .toBeDisabled();
  await expect.element(screen.getByText("Denials are not read on this server.")).toBeVisible();
});

it("turns the rules off and on through a confirmation and lists denials", async () => {
  const state = {
    kernel: { state: "active", denials: true, whole: ["blog"] } as EdgeKernel,
    denials: [denial],
  };
  const puts = serve(state);
  await using screen = await render(<WebServerKernel />);
  const rules = screen.getByRole("switch", { name: "Kernel rules (AppArmor)" });
  await expect.element(rules).toBeChecked();
  await expect.element(screen.getByText("Active")).toBeVisible();
  await expect.element(screen.getByText(denial.path)).toBeVisible();
  await expect.element(screen.getByText("open r")).toBeVisible();
  await expect.element(screen.getByText("Kernel denials · 1")).toBeVisible();
  await expect
    .element(screen.getByRole("link", { name: "blog" }).first())
    .toHaveAttribute("href", expect.stringContaining(`/sites/${SITE_ID}#files`));

  await rules.click();
  const dialog = page.getByRole("alertdialog");
  await expect.element(dialog.getByText("Turn kernel rules off?")).toBeVisible();
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect.poll(() => document.querySelector("[role=alertdialog]")).toBeNull();
  expect(puts).toEqual([]);
  await expect.element(rules).toBeChecked();

  await rules.click();
  await dialog.getByRole("button", { name: "Turn off" }).click();
  await expect.element(screen.getByText("Off", { exact: true })).toBeVisible();
  await expect.element(rules).not.toBeChecked();
  expect(puts).toEqual([{ off: true }]);

  await rules.click();
  await expect.element(dialog.getByText("Turn kernel rules on?")).toBeVisible();
  await dialog.getByRole("button", { name: "Turn on" }).click();
  await expect.element(rules).toBeChecked();
  expect(puts).toEqual([{ off: true }, { off: false }]);
});

it("keeps the rules on when the sudo prompt is canceled", async () => {
  const state = {
    kernel: { state: "active", denials: true } as EdgeKernel,
    denials: [],
    locked: true,
  };
  const puts = serve(state);
  const stop = sudoOpen.subscribe(() => {
    if (sudoOpen.get()) queueMicrotask(() => sudoDone(false));
  });
  try {
    await using screen = await render(<WebServerKernel />);
    const rules = screen.getByRole("switch", { name: "Kernel rules (AppArmor)" });
    await rules.click();
    await page.getByRole("alertdialog").getByRole("button", { name: "Turn off" }).click();
    await expect.poll(() => document.querySelector("[role=alertdialog]")).toBeNull();
    await expect.element(rules).toBeChecked();
    await expect.element(rules).toBeEnabled();
    expect(puts).toEqual([]);
    await expect.element(screen.getByText("No denials in the last 24 hours.")).toBeVisible();
  } finally {
    stop();
  }
});

it("shows why the rules failed", async () => {
  serve({
    kernel: { state: "error", reason: "the rules are not loaded in the kernel", denials: true },
    denials: [],
  });
  await using screen = await render(<WebServerKernel />);
  await expect.element(screen.getByText("Error", { exact: true })).toBeVisible();
  await expect
    .element(screen.getByText(/the rules are not loaded in the kernel\. Sites keep working/))
    .toBeVisible();
});
