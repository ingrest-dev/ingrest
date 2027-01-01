import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { useEffect, useState } from "react";
import en from "@/locales/en";
import type { TokenItem } from "@/api/gen";
import { render } from "../../../test/render";
import PairAppSheet from "./PairAppSheet";
import TokenSheet from "./TokenSheet";

const text = en.apiPage.pair;
const link = `ingrest://203.0.113.7:35960/pair?v=1&code=igp_${"a".repeat(43)}&cert=${"b".repeat(64)}`;
let status = "pending";
let refuse = false;
let sent: { method: string; path: string; body?: Record<string, unknown> }[] = [];

function respond(body: unknown, code = 200) {
  return new Response(code === 204 ? null : JSON.stringify(body), {
    status: code,
    headers: { "Content-Type": code < 400 ? "application/json" : "application/problem+json" },
  });
}

function useOpened() {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const id = setTimeout(() => setOpen(true));
    return () => clearTimeout(id);
  }, []);
  return [open, setOpen] as const;
}

function Pairing() {
  const [open, setOpen] = useOpened();
  return (
    <>
      <button onClick={() => setOpen(true)}>reopen</button>
      <PairAppSheet open={open} onOpenChange={setOpen} />
    </>
  );
}

const token: TokenItem = {
  id: "01a16e00-0000-7000-8000-000000000001",
  name: "laptop",
  prefix: "igt_abcdef",
  scopes: ["nodes:read", "backups:device"],
  allowed_cidrs: [],
  sources: [],
  blocked_sources: [],
  created_at: "2026-12-31T10:00:00Z",
  app: "linux",
};

function Editing({ app }: { app?: TokenItem["app"] }) {
  const [open, setOpen] = useOpened();
  return (
    <TokenSheet
      open={open}
      onOpenChange={setOpen}
      token={{ ...token, app, scopes: app ? token.scopes : ["nodes:read"] }}
      scopes={["nodes:read", "nodes:write", "sites:read", "sites:write"]}
    />
  );
}

beforeEach(async () => {
  await page.viewport(1440, 900);
  status = "pending";
  refuse = false;
  sent = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace("/api/v1", "");
    if (input.method !== "GET")
      sent.push({
        method: input.method,
        path,
        body: input.method === "DELETE" ? undefined : await input.json(),
      });
    if (path === "/pair/codes" && refuse)
      return respond({ status: 409, code: "no_address", title: "Conflict" }, 409);
    if (path === "/pair/codes")
      return respond(
        {
          id: `code-${sent.length}`,
          link,
          address: "203.0.113.7:35960",
          expires_at: new Date(Date.now() + 600_000).toISOString(),
        },
        201,
      );
    if (input.method === "DELETE") {
      if (status !== "used") status = "gone";
      return respond(null, 204);
    }
    if (path.startsWith("/pair/codes/") && status === "gone")
      return respond({ status: 404, code: "not_found", title: "Not Found" }, 404);
    if (path.startsWith("/pair/codes/"))
      return respond({ status, name: status === "used" ? "laptop" : undefined });
    return respond({ items: [], ...token });
  });
});
afterEach(() => vi.unstubAllGlobals());

it("walks from the form to a connected app, and gives a new link after an expired one", async () => {
  await using screen = await render(<Pairing />);
  await screen.getByRole("switch", { name: text.backups, exact: false }).click();
  await screen.getByRole("button", { name: text.create }).click();
  const open = screen.getByRole("button", { name: text.open });
  await expect.element(open).toHaveAttribute("href", link);
  const box = document.querySelector<HTMLElement>("[data-slot=code-block-content]")!;
  expect(box.textContent).toBe(link);
  expect(box.scrollWidth).toBeLessThanOrEqual(box.clientWidth);
  expect(sent).toEqual([
    { method: "POST", path: "/pair/codes", body: { backups: true, origin: location.origin } },
  ]);
  status = "expired";
  await expect.element(screen.getByText(text.expired)).toBeVisible();
  expect(document.body.textContent).not.toContain("igp_");
  status = "pending";
  await screen.getByRole("button", { name: text.again }).click();
  await expect
    .element(screen.getByRole("switch", { name: text.backups, exact: false }))
    .toHaveAttribute("aria-checked", "true");
  await screen.getByRole("button", { name: text.create }).click();
  await expect.element(open).toBeVisible();
  status = "used";
  await expect.element(screen.getByText("Connected: laptop")).toBeVisible();
  expect(document.body.textContent).not.toContain("igp_");
});

it("asks for no backup rights unless they are turned on, and cancels the link", async () => {
  await using screen = await render(<Pairing />);
  await screen.getByRole("button", { name: text.create }).click();
  await screen.getByRole("button", { name: text.cancel }).click();
  await expect.poll(() => sent.map((x) => x.method)).toEqual(["POST", "DELETE"]);
  expect(sent[0].body?.backups).toBe(false);
  expect(sent[1].path).toBe("/pair/codes/code-1");
  await expect.poll(() => document.querySelector("[data-slot=sheet-body]")).toBeNull();
});

it("keeps a live link after closing, and ends with the panel that forgot it", async () => {
  await using screen = await render(<Pairing />);
  const reopen = async () => {
    await expect.poll(() => document.querySelector("[data-slot=sheet-body]")).toBeNull();
    [...document.querySelectorAll("button")].find((b) => b.textContent === "reopen")!.click();
  };
  await screen.getByRole("button", { name: text.create }).click();
  await expect.element(screen.getByRole("button", { name: text.open })).toBeVisible();
  await screen.getByRole("button", { name: en.common.close }).first().click();
  await reopen();
  await expect.element(screen.getByRole("button", { name: text.open })).toBeVisible();
  expect(sent).toHaveLength(1);
  status = "gone";
  await expect.element(screen.getByText(text.expired)).toBeVisible();
  await screen.getByRole("button", { name: en.common.close }).first().click();
  await reopen();
  await expect.element(screen.getByRole("button", { name: text.create })).toBeVisible();
});

it("says so when the app connected just before the link was cancelled", async () => {
  await using screen = await render(<Pairing />);
  await screen.getByRole("button", { name: text.create }).click();
  await expect.element(screen.getByRole("button", { name: text.cancel })).toBeVisible();
  status = "used";
  await screen.getByRole("button", { name: text.cancel }).click();
  await expect.element(screen.getByText("Connected: laptop")).toBeVisible();
});

it("explains a panel without an address an app can use", async () => {
  refuse = true;
  await using screen = await render(<Pairing />);
  await screen.getByRole("button", { name: text.create }).click();
  await expect.element(screen.getByText(en.settings.public.noAddress)).toBeVisible();
  refuse = false;
  await screen.getByRole("button", { name: text.create }).click();
  await expect.element(screen.getByRole("button", { name: text.open })).toBeVisible();
});

it("keeps, drops and returns the backup right of an app token", async () => {
  await using screen = await render(<Editing app="linux" />);
  const right = screen.getByRole("switch", { name: text.scope, exact: false });
  const shown = () =>
    document.querySelector("[data-slot=sheet-body] form .font-mono")?.textContent ?? "";
  await expect.poll(shown).toBe("nodes:read backups:device");
  await right.click();
  await expect.poll(shown).toBe("nodes:read");
  await right.click();
  await expect.poll(shown).toBe("nodes:read backups:device");
  await screen.getByRole("button", { name: en.common.save }).click();
  await expect.poll(() => sent.length).toBe(1);
  expect(sent[0].body?.scopes).toEqual(["nodes:read", "backups:device"]);
});

it("offers no backup right to an ordinary token", async () => {
  await using screen = await render(<Editing />);
  await expect.element(screen.getByRole("button", { name: en.common.save })).toBeVisible();
  expect(screen.getByRole("switch", { name: text.scope, exact: false }).query()).toBeNull();
});
