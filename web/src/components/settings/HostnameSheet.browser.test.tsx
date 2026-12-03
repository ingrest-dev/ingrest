import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { Toaster } from "@/components/ui/toast";
import SettingsSystem from "./SettingsSystem";

let hostname = "";
let puts: string[] = [];
let reply: (name: string) => Response | null = () => null;
let cloudHosts = false;

const json = (body: unknown, status = 200) =>
  Response.json(body, {
    status,
    headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" },
  });

beforeEach(() => {
  hostname = "web1";
  puts = [];
  reply = () => null;
  cloudHosts = false;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/system/hostname" && input.method === "PUT") {
      const { name } = (await input.json()) as { name: string };
      puts.push(name);
      const r = reply(name);
      if (r) return r;
      hostname = name.trim().toLowerCase();
      return json({ name: hostname, cloud_hosts: cloudHosts });
    }
    if (path === "/panel/system")
      return json({
        binary: "/opt/ingrest/bin/ingrest",
        config: "/opt/ingrest/etc/config.yaml",
        data_bytes: 1,
        data_dir: "/opt/ingrest/data",
        db_bytes: 1,
        go: "go1.27",
        started_at: "2026-11-12T00:00:00Z",
        systemd: true,
        version: "dev",
      });
    if (path === "/nodes/local")
      return json({
        id: "local",
        name: "local",
        remote: false,
        online: true,
        created_at: "2026-11-01T00:00:00Z",
        host: {
          hostname,
          os: "linux",
          platform: "debian",
          version: "13",
          kernel: "6.12",
          arch: "x86_64",
        },
        runtimes: [],
      });
    if (path === "/webserver") return json({});
    return json({ title: "not found", status: 404 }, 404);
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

const row = () => document.querySelector("dd span")?.textContent ?? "";

async function change(value: string) {
  await page.getByRole("button", { name: "Change host name" }).click();
  const input = page.getByLabelText("Host name", { exact: true }).and(page.getByRole("textbox"));
  await expect.element(input).toHaveValue(hostname);
  await userEvent.clear(input);
  if (value) await userEvent.fill(input, value);
  return input;
}

it("changes the host name; bad names and refusals keep the old one", async () => {
  await page.viewport(1440, 900);
  await using _screen = await render(
    <>
      <SettingsSystem />
      <Toaster />
    </>,
  );
  await expect.poll(row).toBe("web1");

  const input = await change("");
  const save = page.getByRole("button", { name: "Save" });
  await expect.element(save).toBeDisabled();
  await userEvent.fill(input, "WEB1");
  await expect.element(save).toBeDisabled();

  reply = () =>
    json(
      {
        title: "Bad Request",
        status: 400,
        code: "invalid",
        detail: "use lowercase letters",
        errors: [{ location: "body.name", message: "use lowercase letters" }],
      },
      400,
    );
  await userEvent.clear(input);
  await userEvent.fill(input, "bad_name");
  await save.click();
  await expect.element(page.getByText("use lowercase letters")).toBeVisible();
  expect(puts).toEqual(["bad_name"]);
  expect(hostname).toBe("web1");

  reply = () =>
    json(
      {
        title: "Conflict",
        status: 409,
        code: "container",
        detail: "this server is a container: set the name on its host",
      },
      409,
    );
  await userEvent.clear(input);
  await userEvent.fill(input, "web-2");
  await save.click();
  await expect
    .element(page.getByRole("alert"))
    .toHaveTextContent("this server is a container: set the name on its host");
  await expect.element(page.getByText("use lowercase letters")).not.toBeInTheDocument();
  await page.getByRole("button", { name: "Cancel" }).click();
  await expect.element(page.getByRole("dialog", { name: "Host name" })).not.toBeInTheDocument();
  await expect.poll(row).toBe("web1");

  reply = () => null;
  await change("Web-2");
  await page.getByRole("button", { name: "Save" }).click();
  await expect.element(page.getByRole("dialog", { name: "Host name" })).not.toBeInTheDocument();
  await expect.poll(row).toBe("web-2");
  await expect.element(page.getByText("Host name changed", { exact: true })).toBeVisible();
  expect(puts).toEqual(["bad_name", "web-2", "Web-2"]);

  cloudHosts = true;
  await change("web-3");
  await expect.element(page.getByRole("alert")).not.toBeInTheDocument();
  await page.getByRole("button", { name: "Save" }).click();
  await expect.poll(row).toBe("web-3");
  await expect.element(page.getByText(/cloud-init rewrites \/etc\/hosts/)).toBeVisible();
});
