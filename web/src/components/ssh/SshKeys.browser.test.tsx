import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { Toaster } from "@/components/ui/toast";
import SettingsPage from "@/pages/SettingsPage";
import SshKeys from "./SshKeys";

type K = { id: string; type: string; comment: string; fingerprint: string; options: string };
let store: Record<string, K[]>;
let seq: number;
let pending: unknown;
let gate: Promise<void> | undefined;

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  seq = 0;
  pending = undefined;
  gate = undefined;
  store = {
    root: [
      { id: "k1", type: "ssh-ed25519", comment: "laptop", fingerprint: "SHA256:aaa", options: "" },
    ],
    deploy: [],
  };
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/ssh/confirm") {
      await gate;
      pending = undefined;
      return respond({});
    }
    if (path === "/ssh")
      return respond({ available: true, managed: true, ports: [22, 2222], addresses: [], pending });
    if (path === "/ssh/users")
      return respond({
        items: Object.entries(store).map(([name, keys]) => ({ name, keys: keys.length })),
      });
    const m = /^\/ssh\/users\/([^/]+)\/keys(?:\/([^/]+))?$/.exec(path);
    if (m && input.method === "POST") {
      const { key } = (await input.json()) as { key: string };
      const [type, , comment] = key.split(" ");
      store[m[1]].push({
        id: `n${++seq}`,
        type,
        comment,
        fingerprint: `SHA256:n${seq}`,
        options: "",
      });
      return respond({});
    }
    if (m && input.method === "DELETE") {
      store[m[1]] = store[m[1]].filter((k) => k.id !== m[2]);
      return respond({});
    }
    if (m) return respond({ items: store[m[1]] });
    return respond({});
  });
});
afterEach(() => vi.unstubAllGlobals());

it("keys follow each add, delete and user switch", async () => {
  await using screen = await render(<SshKeys />);
  const rows = () =>
    [...screen.container.querySelectorAll("tbody tr")]
      .map((r) => r.textContent ?? "")
      .filter((t) => !t.includes("No keys"));
  const names = () => rows().map((t) => (/(laptop|work|ci)/.exec(t) ?? [""])[0]);
  await vi.waitFor(() => expect(names()).toEqual(["laptop"]));

  await page.getByRole("button", { name: "Key", exact: true }).click();
  await userEvent.fill(page.getByRole("dialog").getByRole("textbox"), "ssh-ed25519 AAAA work");
  await page.getByRole("dialog").getByRole("button", { name: "Add key" }).click();
  await vi.waitFor(() => expect(names()).toEqual(["laptop", "work"]));
  expect(store.root.map((k) => k.comment)).toEqual(["laptop", "work"]);

  await page
    .getByRole("row", { name: /laptop/ })
    .getByRole("button", { name: "Delete" })
    .click();
  await page.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();
  await vi.waitFor(() => expect(names()).toEqual(["work"]));
  expect(store.root.map((k) => k.comment)).toEqual(["work"]);

  await page.getByRole("combobox", { name: "User" }).click();
  await page.getByRole("option", { name: /deploy/ }).click();
  await vi.waitFor(() => expect(names()).toEqual([]));
  expect(screen.container.textContent).toContain("No keys");

  await page.getByRole("button", { name: "Key", exact: true }).click();
  await userEvent.fill(page.getByRole("dialog").getByRole("textbox"), "ssh-ed25519 BBBB ci");
  await page.getByRole("dialog").getByRole("button", { name: "Add key" }).click();
  await vi.waitFor(() => expect(names()).toEqual(["ci"]));
  expect(store.deploy.map((k) => k.comment)).toEqual(["ci"]);
  expect(store.root.map((k) => k.comment)).toEqual(["work"]);
});

it("the SSH confirm bar shows once on both SSH sections and nowhere else", async () => {
  pending = { port: 2222, previous: 22, deadline: new Date(Date.now() + 120_000).toISOString() };
  await using _screen = await render(<SettingsPage />, { path: "/settings#ssh-keys" });
  const bars = () => document.body.textContent?.split("Confirm SSH port 2222").length ?? 0;
  await expect.element(page.getByRole("button", { name: "Back to 22" })).toBeVisible();
  expect(bars()).toBe(2);
  await page.getByRole("tab", { name: "Server" }).click();
  await expect.element(page.getByRole("button", { name: "Back to 22" })).toBeVisible();
  expect(bars()).toBe(2);
  await page.getByRole("tab", { name: "Profile" }).click();
  await expect.element(page.getByRole("button", { name: "Back to 22" })).not.toBeInTheDocument();
});

it("a confirm that ends after leaving SSH and coming back does not warn of expiry", async () => {
  pending = { port: 2222, previous: 22, deadline: new Date(Date.now() + 120_000).toISOString() };
  let release = () => {};
  gate = new Promise((r) => (release = r));
  await using _screen = await render(
    <>
      <SettingsPage />
      <Toaster />
    </>,
    { path: "/settings#ssh-keys" },
  );
  await page.getByRole("button", { name: "Login works" }).click();
  await page.getByRole("tab", { name: "Profile" }).click();
  await page.getByRole("tab", { name: "Server" }).click();
  await expect.element(page.getByRole("button", { name: "Back to 22" })).toBeVisible();
  release();
  await expect.element(page.getByText("Port 2222 confirmed, 22 is closed")).toBeVisible();
  await expect.element(page.getByRole("button", { name: "Back to 22" })).not.toBeInTheDocument();
  expect(document.body.textContent).not.toContain("was not confirmed");
});
