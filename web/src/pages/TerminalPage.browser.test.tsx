import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { Recording, TermUser } from "@/api/gen";
import { render } from "../../test/render";
import { findProblems } from "../../e2e/checks";
import { act } from "react";
import { setCurrentNode, useNode } from "@/composables/node";
import { useSwitchNode } from "@/composables/nodeSwitch";
import TerminalPage from "./TerminalPage";

const ann: TermUser = {
  id: "01a16e00-0000-7000-8000-0000000000a1",
  name: "ann",
  uid: 1001,
  home: "/home/ann",
  shell: "/bin/bash",
  sudo: true,
  password: true,
  keys: 1,
  created: true,
  state: "ok",
  created_at: "2026-11-11T10:00:00Z",
};

let users: TermUser[] = [];
let root = false;
let opened: Record<string, unknown>[] = [];
let settingsPut: unknown[] = [];
let settingsFail = 0;
let recordings: Recording[] = [];
let ticketOk = false;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" },
  });
}

beforeEach(() => {
  users = [];
  root = false;
  opened = [];
  settingsPut = [];
  settingsFail = 0;
  recordings = [];
  ticketOk = false;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path.startsWith("/nodes/")) return respond({ name: "host", host: { hostname: "host" } });
    if (path === "/terminal/users") return respond({ items: users });
    if (path === "/terminal/recordings") return respond({ items: recordings });
    if (path === "/terminal/settings" && settingsFail > 0) {
      settingsFail--;
      return respond({ status: 404, detail: "no such endpoint" }, 404);
    }
    if (path === "/terminal/settings") {
      if (input.method === "PUT") {
        const body = await input.json();
        settingsPut.push(body);
        root = body.root_shell;
      }
      return respond({ root_shell: root });
    }
    if (path === "/terminal/shells")
      return respond({
        shells: ["/bin/bash"],
        default: "/bin/bash",
        login_shells: ["/bin/bash"],
        login_default: "/bin/bash",
        home: "/root",
        user: "root",
      });
    if (path === "/terminal" && input.method === "POST") {
      opened.push(await input.json());
      if (ticketOk) return respond({ ticket: "t", path: "/api/v1/terminal" });
      return respond({ status: 409, code: "test_stop", detail: "stop" }, 409);
    }
    if (path === "/account/sudo")
      return respond({ active: true, expires_at: new Date(Date.now() + 600_000).toISOString() });
    return respond({ items: [] });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function stubReadySocket() {
  vi.stubGlobal(
    "WebSocket",
    class {
      static OPEN = 1;
      readyState = 1;
      binaryType = "";
      onmessage: ((ev: { data: string }) => void) | null = null;
      onclose: (() => void) | null = null;
      constructor() {
        setTimeout(() =>
          this.onmessage?.({ data: JSON.stringify({ type: "ready", recording: "r1" }) }),
        );
      }
      send() {}
      close() {}
    },
  );
}
const size = () => /\d+×\d+/.test(document.body.textContent ?? "");
const rec = () => !!document.querySelector("span.bg-destructive.rounded-full");
function tabLabels() {
  return [...document.querySelectorAll("span")]
    .map((s) => s.textContent ?? "")
    .filter((s) => /^\w+@\S+ · \d$/.test(s));
}

function NodePage() {
  const node = useNode();
  const go = useSwitchNode();
  return (
    <>
      <TerminalPage key={node} />
      <button type="button" onClick={() => void go("01a16e00-0000-7000-8000-0000000000b2")}>
        Switch node
      </button>
    </>
  );
}

describe("terminal page", () => {
  it("opens nothing as root until a user exists or root is allowed", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<TerminalPage />, { path: "/terminal" });
    await expect.element(screen.getByText("The terminal opens as a named user")).toBeVisible();
    expect(tabLabels()).toEqual([]);
    expect(screen.getByRole("button", { name: "New session" }).query()).toBeNull();
    expect(opened).toEqual([]);

    await screen.getByRole("button", { name: "Open as root instead" }).click();
    await screen.getByRole("alertdialog").getByRole("button", { name: "Allow root shell" }).click();
    await expect.poll(() => settingsPut).toEqual([{ root_shell: true }]);
    await expect.poll(tabLabels).toEqual(["root@host · 1"]);
    await expect
      .element(screen.getByText("The terminal opens as a named user"))
      .not.toBeInTheDocument();
  });

  it("starts as the first terminal user and keeps the start directory", async () => {
    users = [ann];
    await using screen = await render(<TerminalPage />, { path: "/terminal?cwd=/srv/app" });
    await expect.poll(tabLabels).toEqual(["ann@host · 1"]);
    await screen.getByRole("button", { name: "Confirm and open" }).click();
    await expect.poll(() => opened).toEqual([{ cwd: "/srv/app", user: ann.id }]);
    expect(screen.getByText("Open as root instead").query()).toBeNull();
  });

  it("starts as root when allowed and no user is listed", async () => {
    root = true;
    await using screen = await render(<TerminalPage />, { path: "/terminal" });
    await expect.poll(tabLabels).toEqual(["root@host · 1"]);
    await screen.getByRole("button", { name: "Confirm and open" }).click();
    await expect.poll(() => opened).toEqual([{}]);
  });

  it("reopens a user tab, not root, after the last tab closes", async () => {
    users = [ann];
    await using screen = await render(<TerminalPage />, { path: "/terminal" });
    await expect.poll(tabLabels).toEqual(["ann@host · 1"]);
    await screen.getByRole("button", { name: "Close" }).first().click();
    await expect.poll(tabLabels).toEqual(["ann@host · 1"]);
    expect(screen.getByText("The terminal opens as a named user").query()).toBeNull();
  });

  it("keeps the focus rings of the tab bar whole", async () => {
    users = [ann];
    root = true;
    await page.viewport(1440, 900);
    await using screen = await render(<TerminalPage />, { path: "/terminal" });
    await expect.poll(tabLabels).toEqual(["ann@host · 1"]);
    await expect.element(screen.getByRole("button", { name: "Close" }).first()).toBeVisible();
    expect(findProblems().filter((p) => p.startsWith("focus ring"))).toEqual([]);
  });

  it("switches and closes tabs from the keyboard", async () => {
    root = true;
    await page.viewport(1440, 900);
    await using screen = await render(<TerminalPage />, { path: "/terminal" });
    await expect.poll(tabLabels).toEqual(["root@host · 1"]);
    await screen.getByRole("button", { name: "New session" }).click();
    await expect.poll(tabLabels).toEqual(["root@host · 1", "root@host · 2"]);
    const tab = (n: number) => screen.getByRole("button", { name: new RegExp(`· ${n}`) });
    const current = () =>
      [...document.querySelectorAll("[aria-current=true]")].map((e) => e.textContent);
    await expect.poll(current).toEqual([expect.stringContaining("· 2")]);
    (tab(1).element() as HTMLElement).focus();
    await userEvent.keyboard("{Enter}");
    await expect.poll(current).toEqual([expect.stringContaining("· 1")]);
    await userEvent.keyboard("{Tab}");
    await expect.element(screen.getByRole("button", { name: "Close" }).first()).toHaveFocus();
    await userEvent.keyboard("{Enter}");
    await expect.poll(tabLabels).toEqual(["root@host · 1"]);
  });

  it("keeps a recording row height while its delete shows on hover and focus", async () => {
    root = true;
    recordings = [
      {
        id: "01a16e00-0000-7000-8000-0000000000b1",
        actor: "admin",
        kind: "container",
        target: "ingrest-edge",
        cols: 80,
        rows: 24,
        duration: 5,
        size: 100,
        started_at: "2026-11-12T10:00:00Z",
        truncated: false,
      },
    ];
    await page.viewport(1440, 900);
    await using screen = await render(<TerminalPage />, { path: "/terminal" });
    const open = screen.getByRole("button", { name: /admin.*ingrest-edge/ });
    await expect.element(open).toBeVisible();
    const row = (open.element() as HTMLElement).parentElement!;
    const del = page.elementLocator(row.querySelector("[aria-label=Delete]")!);
    const height = row.offsetHeight;
    await expect.element(del).not.toBeVisible();
    await userEvent.hover(open);
    await expect.element(del).toBeVisible();
    expect(row.offsetHeight).toBe(height);
    await userEvent.unhover(open);
    await expect.element(del).not.toBeVisible();
    (open.element() as HTMLElement).focus();
    await userEvent.keyboard("{Tab}");
    await expect.element(del).toHaveFocus();
    expect(row.offsetHeight).toBe(height);
  });

  it("shows the error and retries when the settings fail to load", async () => {
    users = [ann];
    settingsFail = 1;
    await using screen = await render(<TerminalPage />, { path: "/terminal" });
    await expect.element(screen.getByText("no such endpoint")).toBeVisible();
    expect(tabLabels()).toEqual([]);
    await screen.getByRole("button", { name: "Try again" }).click();
    await expect.poll(tabLabels).toEqual(["ann@host · 1"]);
  });

  it("works the first tab out again after a node switch", async () => {
    users = [ann];
    await using screen = await render(<NodePage />, { path: "/terminal" });
    await expect.poll(tabLabels).toEqual(["ann@host · 1"]);
    const before = screen.getByRole("button", { name: /ann@host · 1/ }).element();
    users = [];
    root = true;
    try {
      await screen.getByRole("button", { name: "Switch node" }).click();
      await expect.poll(tabLabels).toEqual(["root@host · 1"]);
      expect(before.isConnected).toBe(false);
    } finally {
      setCurrentNode("local");
    }
  });

  it("drops the status bar when the last live tab closes", async () => {
    users = [ann];
    ticketOk = true;
    stubReadySocket();
    await using screen = await render(<TerminalPage />, { path: "/terminal" });
    await expect.poll(tabLabels).toEqual(["ann@host · 1"]);
    await screen.getByRole("button", { name: "Confirm and open" }).click();
    await expect.poll(size).toBe(true);
    await expect.poll(rec).toBe(true);
    users = [];
    await act(async () => {
      await screen.client.resetQueries({ queryKey: ["terminal-users"] });
    });
    expect(tabLabels()).toEqual(["ann@host · 1"]);
    expect(size()).toBe(true);
    expect(rec()).toBe(true);
    await screen.getByRole("button", { name: "Close" }).click();
    await expect.poll(() => !!document.querySelector("[data-slot=terminal-empty]")).toBe(true);
    expect(tabLabels()).toEqual([]);
    expect(size()).toBe(false);
    expect(rec()).toBe(false);
  });

  it("drops the old node's status bar after a node switch", async () => {
    users = [ann];
    ticketOk = true;
    stubReadySocket();
    await using screen = await render(<NodePage />, { path: "/terminal" });
    await expect.poll(tabLabels).toEqual(["ann@host · 1"]);
    await screen.getByRole("button", { name: "Confirm and open" }).click();
    await expect.poll(size).toBe(true);
    await expect.poll(rec).toBe(true);
    users = [];
    try {
      await screen.getByRole("button", { name: "Switch node" }).click();
      await expect.poll(() => !!document.querySelector("[data-slot=terminal-empty]")).toBe(true);
      expect(tabLabels()).toEqual([]);
      expect(size()).toBe(false);
      expect(rec()).toBe(false);
    } finally {
      setCurrentNode("local");
    }
  });

  it("remounts a tab with a reused id after a node switch", async () => {
    root = true;
    await using screen = await render(<NodePage />, { path: "/terminal" });
    await expect.poll(tabLabels).toEqual(["root@host · 1"]);
    const before = screen.getByRole("button", { name: /root@host · 1/ }).element();
    try {
      await screen.getByRole("button", { name: "Switch node" }).click();
      await expect.poll(tabLabels).toEqual(["root@host · 1"]);
      expect(before.isConnected).toBe(false);
    } finally {
      setCurrentNode("local");
    }
  });

  it("keeps a tab active after a node switch from a later tab", async () => {
    users = [ann];
    root = true;
    const current = () =>
      [...document.querySelectorAll("[aria-current=true]")]
        .map((b) => tabLabels().find((l) => b.textContent?.includes(l)))
        .filter(Boolean);
    await using screen = await render(<NodePage />, { path: "/terminal" });
    await expect.poll(tabLabels).toEqual(["ann@host · 1"]);
    expect(current()).toEqual(["ann@host · 1"]);
    await screen.getByRole("button", { name: "New session" }).click();
    await screen.getByRole("menuitem", { name: "/bin/bash" }).click();
    await expect.poll(tabLabels).toEqual(["ann@host · 1", "root@host · 2"]);
    expect(current()).toEqual(["root@host · 2"]);
    users = [];
    try {
      await screen.getByRole("button", { name: "Switch node" }).click();
      await expect.poll(tabLabels).toEqual(["root@host · 1"]);
      await expect.poll(current).toEqual(["root@host · 1"]);
    } finally {
      setCurrentNode("local");
    }
  });
});
