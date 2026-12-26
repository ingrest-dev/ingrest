import { beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { PolicyView, UpdateEntry, UpdateItem, UpdatePolicy, UpdatesSummary } from "@/api/gen";
import { act, render } from "../../test/render";
import UpdatesPage from "./UpdatesPage";
import { clickStill } from "../../test/clickStill";

const at = new Date(Date.now() - 3_600_000).toISOString();

const row = (p: Partial<UpdateItem> & Pick<UpdateItem, "key" | "group" | "kind" | "name">) =>
  ({ state: "current", security: false, actions: [], ...p }) as UpdateItem;

const items: UpdateItem[] = [
  row({
    key: "panel",
    group: "panel",
    kind: "panel",
    name: "ingrest",
    current: "0.1.0",
    available: "0.1.1",
    security: true,
    state: "available",
    actions: ["update"],
  }),
  row({
    key: "edge",
    group: "deps",
    kind: "edge",
    name: "ingrest-edge",
    current: "1.31.8.1",
    previous: "1.31.7.4",
    actions: ["rollback"],
  }),
  row({ key: "trivy", group: "deps", kind: "component", name: "trivy", current: "0.76.2" }),
  row({
    key: "docker",
    group: "system",
    kind: "docker",
    name: "docker-ce",
    current: "29.1.2",
    available: "29.1.3",
    state: "stuck",
    stuck: { error: "dpkg lock is held", job_id: "019a-job-docker", since: at },
    actions: ["update"],
  }),
  row({
    key: "os",
    group: "system",
    kind: "os",
    name: "packages",
    available: "2",
    security: true,
    state: "available",
    actions: ["update"],
    os: {
      manager: "apt",
      total: 2,
      security: 1,
      reboot_required: false,
      auto: true,
      auto_supported: true,
      packages: [
        { name: "openssl", version: "3.0.14", from: "3.0.13", security: true },
        { name: "curl", version: "8.5.1", from: "8.5.0", security: false },
      ],
    },
  }),
];

const history: UpdateEntry[] = [
  { at, kind: "edge", object: "ingrest-edge", from: "1.31.7.4", to: "1.31.8.1", result: "ok" },
  { at, kind: "os", object: "packages", to: "openssl curl", actor: "auto", result: "ok" },
  {
    at,
    kind: "panel",
    object: "ingrest",
    from: "0.0.9",
    to: "0.1.0",
    result: "rollback",
    actor: "guard",
  },
];

let groups: (string | null)[] = [];
let cursors: string[] = [];
let paged = false;
let posts: string[] = [];

const basePolicy: UpdatePolicy = {
  window: "04:00",
  reboot: false,
  remove_unused: true,
  panel: { what: "all", when: "notify" },
  deps: { what: "all", when: "notify" },
  tools: { what: "all", when: "notify" },
  os: { what: "security", when: "now" },
  docker: { what: "patch", when: "notify" },
};
let policy: UpdatePolicy = basePolicy;
let osPending = false;
let autoNodes = 0;
let saved: UpdatePolicy[] = [];

beforeEach(() => {
  groups = [];
  cursors = [];
  paged = false;
  posts = [];
  policy = structuredClone(basePolicy);
  osPending = false;
  autoNodes = 0;
  saved = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    let body: unknown = {};
    let status = 200;
    if (input.method === "POST" && url.pathname.includes("/updates/components/")) {
      posts.push(url.pathname.slice(url.pathname.indexOf("/updates/")));
      body = { job_id: "job-c", status: "queued" };
      status = 202;
    } else if (url.pathname.endsWith("/updates/policy") && input.method === "PUT") {
      const next = (await input.json()) as UpdatePolicy;
      saved.push(next);
      policy = next;
      osPending = false;
      body = { job_id: `job-${saved.length}`, status: "queued" };
      status = 202;
    } else if (url.pathname.endsWith("/updates/policy")) {
      const end = `${String((Number(policy.window.slice(0, 2)) + 1) % 24).padStart(2, "0")}${policy.window.slice(2)}`;
      body = {
        policy,
        stored: saved.length > 0,
        next_window: new Date(Date.now() + 3_600_000).toISOString(),
        window_end: end,
        os_supported: true,
        os_external: false,
        os_pending: osPending,
        ...(autoNodes ? { auto_nodes: autoNodes } : {}),
        last_run: {
          window: at,
          step: 5,
          finished: at,
          steps: [
            { name: "containers", jobs: ["c1", "c2"], failed: 1 },
            { name: "edge" },
            { name: "docker", error: "dpkg lock is held" },
            { name: "os", jobs: ["o1"] },
            { name: "panel" },
          ],
        },
      } satisfies PolicyView;
    } else if (url.pathname.endsWith("/webserver/image")) {
      body = { configured: true, available: false, bad: [], current: "ingrest-edge:1.31.8.1" };
    } else if (url.pathname.endsWith("/panel/update")) {
      body = {
        configured: true,
        available: false,
        current: "0.1.0",
        channel: "stable",
        auto: "off",
      };
    } else if (url.pathname.endsWith("/system/updates/auto")) {
      body = {
        supported: true,
        active: true,
        managed: true,
        changed: false,
        installed: true,
        reboot_held: false,
        os: "Debian 13",
        last_installed: [],
        settings: {
          enabled: true,
          window: false,
          reboot: false,
          reboot_time: "05:00",
          remove_unused: true,
          scope: "security",
        },
      };
    } else if (url.pathname.endsWith("/logs")) {
      body = { items: [] };
    } else if (url.pathname.includes("/jobs/")) {
      body = {
        id: url.pathname.split("/").pop(),
        kind: "updates.policy",
        status: "succeeded",
        lines: [],
      };
    } else if (url.pathname.endsWith("/updates")) {
      body = { items, checked_at: at, checking: false } satisfies UpdatesSummary;
    } else if (url.pathname.endsWith("/updates/history")) {
      const group = url.searchParams.get("group");
      groups.push(group);
      const kinds: Record<string, string[]> = {
        panel: ["panel"],
        deps: ["edge", "postgres", "pooler"],
        system: ["docker", "os"],
      };
      const list = (group ? history.filter((h) => kinds[group]!.includes(h.kind)) : history).map(
        (h, i) => ({ ...h, id: `019a-h${i}` }),
      );
      const before = url.searchParams.get("before");
      cursors.push(before ? `${before} ${url.searchParams.get("before_id")}` : "");
      body = !paged
        ? { items: list, more: false }
        : before
          ? { items: list.slice(2), more: false }
          : { items: list.slice(0, 2), more: true };
    }
    return new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    });
  });
});

describe("UpdatesPage", () => {
  it("keeps groups, counts and the stuck banner consistent through filters and tabs", async () => {
    await using screen = await render(<UpdatesPage />, { path: "/updates" });
    const root = screen.container;
    const keys = () =>
      [...root.querySelectorAll("tr[data-key]")].map((r) => r.getAttribute("data-key"));
    const find = (lists: Element[], name: RegExp) =>
      lists
        .flatMap((l) => [...l.querySelectorAll<HTMLElement>("[role=tab]")])
        .find((b) => name.test(b.textContent ?? ""))!;
    const lists = () => [...root.querySelectorAll("[role=tablist]")];
    const pageTab = (name: RegExp) => find(lists().slice(0, 1), name);
    const segment = (name: RegExp) => find(lists().slice(1), name);
    const check = async (want: string[]) => {
      await vi.waitFor(() => expect(keys()).toEqual(want));
      expect(root.querySelectorAll("[data-slot=alert]")).toHaveLength(1);
      expect(root.querySelector("[data-slot=alert]")!.textContent).toContain("dpkg lock is held");
      expect(
        root.querySelector('[data-slot=alert] a[href$="/jobs/019a-job-docker"]'),
      ).not.toBeNull();
      for (const r of root.querySelectorAll("tr[data-key]"))
        expect(r.querySelector("[data-slot=badge][data-status]")).not.toBeNull();
    };

    await check(["panel", "edge", "trivy", "docker", "os"]);
    expect(root.textContent).toContain("0.1.0");
    expect(root.querySelector('tr[data-key=docker] [data-status="err"]')).not.toBeNull();
    expect(root.querySelector('tr[data-key=trivy] [data-status="ok"]')).not.toBeNull();

    await act(() => segment(/^Available\s*3$/).click());
    await check(["panel", "docker", "os"]);

    await act(() => segment(/^Security\s*2$/).click());
    await check(["panel", "os"]);

    expect(root.textContent).not.toContain("openssl");
    const details = [...root.querySelectorAll<HTMLElement>("tr[data-key=os] button")].find(
      (b) => b.textContent === "Details",
    )!;
    await act(() => details.click());
    await vi.waitFor(() => expect(root.textContent).toContain("openssl"));
    expect(root.textContent).toContain("Install security updates now");
    await check(["panel", "os"]);

    await act(() => segment(/^All\s*5$/).click());
    await check(["panel", "edge", "trivy", "docker", "os"]);
    expect(root.textContent).toContain("openssl");

    await act(() => pageTab(/^History$/).click());
    await vi.waitFor(() => expect(root.textContent).toContain("rollback guard"));
    expect(root.textContent).toContain("2 packages");
    expect(groups).toEqual([null]);
    await act(() => segment(/^System$/).click());
    await vi.waitFor(() => expect(groups).toEqual([null, "system"]));
    await vi.waitFor(() => expect(root.textContent).toContain("2 packages"));
    expect(root.textContent).not.toContain("rollback guard");

    await act(() => pageTab(/^Available\s*3$/).click());
    await check(["panel", "edge", "trivy", "docker", "os"]);
  });

  it("installs and rolls back a component through its own endpoints", async () => {
    items.push(
      row({
        key: "railpack",
        group: "deps",
        kind: "component",
        name: "railpack",
        current: "0.43.0",
        available: "0.44.0",
        state: "available",
        actions: ["update"],
      }),
      row({
        key: "restic",
        group: "tools",
        kind: "component",
        name: "restic",
        current: "0.19.2",
        previous: "0.19.1",
        actions: ["rollback"],
      }),
    );
    try {
      await using screen = await render(<UpdatesPage />, { path: "/updates" });
      const root = screen.container;
      const button = (key: string, name: string) =>
        [...root.querySelectorAll<HTMLElement>(`tr[data-key=${key}] button`)].find(
          (b) => b.textContent === name,
        );
      await vi.waitFor(() => expect(button("railpack", "Update")).toBeDefined());
      await act(() => button("railpack", "Update")!.click());
      await vi.waitFor(() => expect(posts).toEqual(["/updates/components/railpack/update"]));
      await act(() => button("restic", "Roll back")!.click());
      const confirm = await vi.waitFor(() => {
        const b = [...document.querySelectorAll<HTMLElement>("[role=alertdialog] button")].find(
          (x) => x.textContent === "Roll back",
        );
        expect(b).toBeDefined();
        return b!;
      });
      expect(document.querySelector("[role=alertdialog]")!.textContent).toContain(
        "The previous version comes back",
      );
      await act(() => confirm.click());
      await vi.waitFor(() =>
        expect(posts).toEqual([
          "/updates/components/railpack/update",
          "/updates/components/restic/rollback",
        ]),
      );
    } finally {
      items.splice(-2);
    }
  });

  it("marks a rebuilt image of the same version", async () => {
    items.push(
      row({
        key: "buildkit",
        group: "deps",
        kind: "component",
        name: "buildkit",
        current: "0.26.2",
        available: "0.26.2",
        rebuild: true,
        state: "available",
      }),
    );
    try {
      await using screen = await render(<UpdatesPage />, { path: "/updates" });
      const root = screen.container;
      await vi.waitFor(() => expect(root.querySelector("tr[data-key=buildkit]")).not.toBeNull());
      expect(root.querySelector("tr[data-key=buildkit]")!.textContent).toContain("rebuilt image");
      expect(root.querySelector("tr[data-key=trivy]")!.textContent).not.toContain("rebuilt image");
    } finally {
      items.pop();
    }
  });

  it("names the controller that holds the panel update back", async () => {
    const panel = items[0]!;
    const steps: [string, UpdateItem["held_by"], string | null][] = [
      ["controller on 0.1.0", { controller: "main", version: "0.1.0" }, "controller main (0.1.0)"],
      ["release before levels", { controller: "main" }, "controller main (an older release)"],
      ["controller updated", undefined, null],
    ];
    try {
      for (const [name, held, want] of steps) {
        panel.held_by = held;
        await using screen = await render(<UpdatesPage />, { path: "/updates" });
        const root = screen.container;
        await vi.waitFor(() => expect(root.querySelector("tr[data-key=panel]")).not.toBeNull());
        const text = root.querySelector("tr[data-key=panel]")!.textContent;
        if (want) expect(text, name).toContain(want);
        else expect(text, name).not.toContain("automatic updates wait");
        expect(root.querySelector("tr[data-key=edge]")!.textContent, name).not.toContain(
          "controller",
        );
      }
    } finally {
      delete panel.held_by;
    }
  });

  it("counts the servers that wait for this one", async () => {
    const panel = items[0]!;
    const held = { controller: "main", version: "0.1.0" };
    const steps: [number | undefined, UpdateItem["held_by"], string | null][] = [
      [undefined, undefined, null],
      [1, undefined, "1 server waits for this one to update"],
      [3, undefined, "3 servers wait for this one to update"],
      [3, held, "3 servers wait for this one to update"],
      [undefined, held, null],
    ];
    try {
      for (const [count, by, want] of steps) {
        panel.waiting_nodes = count;
        panel.held_by = by;
        const name = `${count} nodes, held ${!!by}`;
        await using screen = await render(<UpdatesPage />, { path: "/updates" });
        const root = screen.container;
        await vi.waitFor(() => expect(root.querySelector("tr[data-key=panel]")).not.toBeNull());
        const text = root.querySelector("tr[data-key=panel]")!.textContent;
        if (want) expect(text, name).toContain(want);
        else expect(text, name).not.toContain("for this one to update");
        expect(text.includes("controller main (0.1.0)"), name).toBe(!!by);
      }
    } finally {
      delete panel.waiting_nodes;
      delete panel.held_by;
    }
  });

  it("pages history by time and id, so entries of the same second are not skipped", async () => {
    paged = true;
    await using screen = await render(<UpdatesPage />, { path: "/updates#history" });
    const root = screen.container;
    await vi.waitFor(() => expect(root.textContent).toContain("2 packages"));
    expect(root.textContent).not.toContain("rollback guard");
    const more = [...root.querySelectorAll<HTMLElement>("button")].find(
      (b) => b.textContent === "Show older",
    )!;
    await act(() => more.click());
    await vi.waitFor(() => expect(root.textContent).toContain("rollback guard"));
    expect(cursors).toEqual(["", `${at} 019a-h1`]);
    expect(root.querySelectorAll("tbody tr")).toHaveLength(3);
  });

  async function renderPolicy() {
    const screen = await render(<UpdatesPage />, { path: "/updates#policy" });
    const section = (title: string) =>
      [...document.querySelectorAll<HTMLElement>("[data-slot=sheet-section]")].find(
        (e) => e.querySelector("h3")?.textContent === title,
      )!;
    const buttonIn = (el: HTMLElement | undefined, name: string) =>
      [...(el?.querySelectorAll<HTMLButtonElement>("button") ?? [])].find(
        (b) => b.textContent === name,
      );
    const kinds = () => section("What installs on its own");
    const win = () => section("Maintenance window");
    const shows = async (name: string, value: string) => {
      await vi.waitFor(() =>
        expect(
          [...document.querySelectorAll("[role=combobox]")]
            .find((e) => e.getAttribute("aria-label") === name)
            ?.textContent?.startsWith(value),
        ).toBe(true),
      );
    };
    const choose = async (name: string, option: string) => {
      await clickStill(screen.getByRole("combobox", { name }));
      await clickStill(screen.getByRole("option", { name: option }));
      await shows(name, option);
    };
    const dirty = () => [!!buttonIn(kinds(), "Cancel"), !!buttonIn(win(), "Cancel")];
    await vi.waitFor(() => expect(kinds()).toBeDefined());
    return { screen, section, buttonIn, kinds, win, shows, choose, dirty };
  }

  it("warns that servers wait while the panel only notifies here", async () => {
    autoNodes = 3;
    const { screen, buttonIn, kinds, shows, choose } = await renderPolicy();
    await using _screen = screen;
    const warned = () => !!kinds().textContent?.includes("3 connected servers install");
    await shows("Install time for Panel", "Notify only");
    expect(warned()).toBe(true);
    await choose("Install time for Panel", "In the window");
    await vi.waitFor(() => expect(warned()).toBe(false));
    await act(() => buttonIn(kinds(), "Cancel")!.click());
    await shows("Install time for Panel", "Notify only");
    await vi.waitFor(() => expect(warned()).toBe(true));
    await choose("Install time for Panel", "As soon as found");
    await act(() => buttonIn(kinds(), "Save")!.click());
    await vi.waitFor(() => expect(saved).toHaveLength(1));
    await vi.waitFor(() => expect(warned()).toBe(false));
  });

  const savedOnce = { ...basePolicy, panel: { what: "all", when: "window" } } as UpdatePolicy;
  const savedTwice = { ...savedOnce, window: "23:30" };
  const savedTools = { ...savedTwice, tools: { what: "security", when: "now" } } as UpdatePolicy;

  it("saves each settings block on its own and keeps the other block's edits", async () => {
    const { screen, buttonIn, kinds, win, shows, choose, dirty } = await renderPolicy();
    await using _screen = screen;
    const reboot = () => screen.getByRole("switch", { name: "Reboot when needed" });

    expect(screen.container.querySelector("[role=tab][aria-selected=true]")?.textContent).toMatch(
      /^Available/,
    );
    await shows("Install time for Panel", "Notify only");
    expect(win().textContent).toContain("1 of 2 jobs failed");
    expect(win().textContent).toContain("Ends at 05:00");
    await shows("Versions for OS packages", "Security only");
    expect(dirty()).toEqual([false, false]);

    await choose("Install time for Panel", "In the window");
    await clickStill(reboot());
    await vi.waitFor(() => expect(dirty()).toEqual([true, true]));
    await clickStill(screen.getByRole("combobox", { name: "Install time for Docker Engine" }));
    const options = () => {
      const id = document
        .querySelector('[aria-label="Install time for Docker Engine"]')
        ?.getAttribute("aria-controls");
      const list = id ? document.getElementById(id) : null;
      return [...(list?.querySelectorAll<HTMLElement>("[role=option]") ?? [])];
    };
    await vi.waitFor(() =>
      expect(options().map((o) => o.textContent)).toEqual(["Notify only", "In the window"]),
    );
    await act(() => options()[0]!.click());
    await shows("Install time for Docker Engine", "Notify only");

    await act(() => buttonIn(kinds(), "Save")!.click());
    await vi.waitFor(() => expect(saved).toHaveLength(1));
    expect(saved[0]).toEqual(savedOnce);
    await vi.waitFor(() => expect(dirty()).toEqual([false, true]));
    await shows("Install time for Panel", "In the window");
    await expect.element(reboot()).toBeChecked();

    await act(() => buttonIn(win(), "Cancel")!.click());
    await vi.waitFor(() => expect(dirty()).toEqual([false, false]));
    await expect.element(reboot()).not.toBeChecked();

    await screen.getByLabelText("Starts at").fill("23:30");
    await vi.waitFor(() => expect(win().textContent).toContain("Ends at 00:30"));
    await choose("Versions for Panel containers", "Patch releases");
    await act(() => buttonIn(win(), "Save")!.click());
    await vi.waitFor(() => expect(saved).toHaveLength(2));
    expect(saved[1]).toEqual(savedTwice);
    await vi.waitFor(() => expect(dirty()).toEqual([true, false]));
    await shows("Versions for Panel containers", "Patch releases");
    await act(() => buttonIn(kinds(), "Cancel")!.click());
    await shows("Versions for Panel containers", "All, including major");
  });

  it("rewrites a pending OS policy and then saves the next block edit", async () => {
    saved = [savedOnce, savedTwice];
    policy = structuredClone(savedTwice);
    osPending = true;
    const { screen, buttonIn, kinds, win, shows, choose, dirty } = await renderPolicy();
    await using _screen = screen;
    await shows("Versions for Panel containers", "All, including major");
    expect(dirty()).toEqual([false, false]);

    await vi.waitFor(() => expect(buttonIn(win(), "Rewrite")).toBeDefined());
    await act(() => buttonIn(win(), "Rewrite")!.click());
    await vi.waitFor(() => expect(saved).toHaveLength(3));
    expect(saved[2]).toEqual(savedTwice);
    await vi.waitFor(() => expect(buttonIn(win(), "Rewrite")).toBeUndefined());

    await choose("Install time for Host tools", "As soon as found");
    await choose("Versions for Host tools", "Security only");
    await vi.waitFor(() => expect(dirty()).toEqual([true, false]));
    await act(() => buttonIn(kinds(), "Save")!.click());
    await vi.waitFor(() => expect(saved).toHaveLength(4));
    expect(saved[3]).toEqual(savedTools);
    await vi.waitFor(() => expect(dirty()).toEqual([false, false]));
    await shows("Install time for Panel containers", "Notify only");
  });

  it("explains the OS package choices and keeps them in step with the OS tab", async () => {
    saved = [savedTools];
    policy = structuredClone(savedTools);
    const { screen, section, buttonIn, kinds, shows, choose, dirty } = await renderPolicy();
    await using _screen = screen;
    await shows("Versions for OS packages", "Security only");
    expect(dirty()).toEqual([false, false]);

    const kindsText = () => kinds().textContent ?? "";
    expect(kindsText()).toContain("security updates, on Debian also point releases");
    await choose("Versions for OS packages", "All repositories");
    await vi.waitFor(() => expect(kindsText()).toContain("docker-ce from Docker's repository"));
    await vi.waitFor(() => expect(dirty()).toEqual([true, false]));
    await act(() => buttonIn(kinds(), "Cancel")!.click());
    await shows("Versions for OS packages", "Security only");
    expect(kindsText()).toContain("on Debian also point releases");
    await choose("Versions for OS packages", "Distribution updates");
    await choose("Install time for OS packages", "In the window");
    await act(() => buttonIn(kinds(), "Save")!.click());
    await vi.waitFor(() => expect(saved).toHaveLength(2));
    expect(saved[1]).toEqual({ ...savedTools, os: { what: "distro", when: "window" } });
    await vi.waitFor(() => expect(dirty()).toEqual([false, false]));
    await shows("Versions for OS packages", "Distribution updates");
    expect(kindsText()).toContain("every update of the distribution, like apt upgrade");

    await clickStill(screen.getByRole("tab", { name: "Panel" }));
    await vi.waitFor(() => expect(section("Channel")).toBeDefined());
    await clickStill(screen.getByRole("tab", { name: "OS packages" }));
    await vi.waitFor(() => expect(document.body.textContent).toContain("Install now"));
    expect(document.body.textContent).toContain(
      "like apt upgrade over the Debian or Ubuntu repositories",
    );
  });
});
