import { beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import { render } from "../../../test/render";
import InstalledSheet from "./InstalledSheet";

const ID = "01960000-0000-7000-8000-0000000000b1";
const PG = "01960000-0000-7000-8000-0000000000b2";
let poolerOn: boolean;
let planLocked: boolean;
let plans: number;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

beforeEach(() => {
  poolerOn = false;
  planLocked = true;
  plans = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === `/library/installs/${ID}`)
      return respond({
        id: ID,
        name: "wiki",
        slug: "wikijs",
        version: "1",
        latest: "2",
        status: "installed",
        schema: [],
        params: {},
        pg_instance: PG,
        pg_database: "wiki",
        pg_pooled: true,
        updated_at: "2026-11-09T10:00:00Z",
        created_at: "2026-11-09T10:00:00Z",
      });
    if (path === `/library/installs/${ID}/change`) {
      plans++;
      if (planLocked) return respond({ status: 403, code: "sudo_required" }, 403);
      return respond({
        valid: true,
        backup: false,
        changes: 0,
        diff: "",
        from: "1",
        to: "2",
        services: [],
      });
    }
    if (path === `/postgres/${PG}/pooler`)
      return respond({
        enabled: poolerOn,
        state: poolerOn ? "running" : "off",
        settings: {},
        pooled: [],
      });
    return respond([]);
  });
});

it("tells a pooled app with the pooler off how to get its database back", async () => {
  await using screen = await render(<InstalledSheet id={ID} open />);
  const toggle = screen.getByRole("switch", { name: "Connect through the pooler" });
  await expect.element(toggle).toBeChecked();
  const hint = screen.getByText(/the app has no database\. Switch it to a direct connection/);
  await expect.element(hint).toBeVisible();
  await toggle.click();
  await expect.element(hint).not.toBeInTheDocument();
  await toggle.click();
  await expect.element(hint).toBeVisible();
});

it("previews an upgrade only after sudo and closes the preview when sudo is declined", async () => {
  await using screen = await render(<InstalledSheet id={ID} open />);
  const preview = page.getByRole("dialog", { name: /Update wiki to/ });
  const upgrade = screen.getByRole("button", { name: "Update", exact: true }).first();
  await upgrade.click();
  await vi.waitFor(() => expect(sudoOpen.get()).toBe(true));
  await expect.element(preview).toBeVisible();
  sudoDone(false);
  await expect.element(preview).not.toBeInTheDocument();
  expect(plans).toBe(1);
  await expect.element(screen.getByText("sudo canceled")).not.toBeInTheDocument();
  await upgrade.click();
  await vi.waitFor(() => expect(sudoOpen.get()).toBe(true));
  planLocked = false;
  sudoDone(true);
  await vi.waitFor(() => expect(plans).toBe(3));
  await expect.element(page.getByRole("dialog", { name: /Update wiki to 2/ })).toBeVisible();
});
