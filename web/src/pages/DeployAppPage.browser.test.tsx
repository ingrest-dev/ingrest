import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { App } from "@/api/gen";
import { useRoute } from "@/lib/nav";
import { render } from "../../test/render";
import DeployAppPage from "./DeployAppPage";

const ID = "01960000-0000-7000-8000-000000000001";
const STAMP = "2026-11-01T10:00:00Z";

type Body = {
  name: string;
  base_updated_at?: string;
  spec: App["spec"];
  env: { key: string; value?: string; secret: boolean; preview?: boolean }[];
};

let current: App;
let listed: App | undefined;
let others: App[];
let puts: Body[];
let putReply: (b: Body) => Response;
let checks: { host_key?: string; source: App["spec"]["source"] }[];
let checkReply: (b: { host_key?: string }) => object;
let actions: string[];
let backupSets: object[];

function respond(body: unknown, status = 200, type = "application/json") {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": type } });
}

function problem(status: number, extra: object) {
  return respond({ status, title: "error", ...extra }, status, "application/problem+json");
}

function app(over: Partial<App> = {}): App {
  return {
    id: ID,
    name: "shop",
    kind: "container",
    status: "live",
    paused: false,
    updated_at: STAMP,
    webhook_url: `/hooks/git/${ID}`,
    spec: {
      source: {
        provider: "github",
        auth: "none",
        url: "https://github.com/acme/shop.git",
        trigger: "branch",
        branch: "main",
      },
      build: { builder: "dockerfile", dockerfile: "Dockerfile" },
      run: { port: 3000, runtime: "docker", keep: 5 },
    },
    env: [
      { key: "PLAIN", value: "1", scope: "runtime", secret: false, preview: true },
      { key: "SECRET", value: "", scope: "runtime", secret: true, preview: false },
    ],
    ...over,
  } as unknown as App;
}

beforeEach(() => {
  current = app();
  listed = undefined;
  others = [];
  puts = [];
  checks = [];
  actions = [];
  backupSets = [];
  checkReply = () => ({ ok: true, branches: ["master", "dev"], tags: [], default: "master" });
  putReply = (b) => {
    current = { ...current, spec: b.spec, updated_at: "2026-11-01T11:00:00Z" };
    return respond(current);
  };
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (input.method === "PUT" && path === `/apps/${ID}`) {
      const body = (await input.json()) as Body;
      puts.push(body);
      return putReply(body);
    }
    if (input.method === "POST" && path === `/apps/${ID}/paused`) return respond({});
    if (input.method === "POST" && path === "/apps/source/check") {
      const body = (await input.json()) as (typeof checks)[number];
      checks.push(body);
      return respond({ found: true, ...checkReply(body) });
    }
    if (
      input.method === "POST" &&
      (path === `/apps/${ID}/deploy` || path === `/apps/${ID}/restart`)
    ) {
      actions.push(path.split("/").pop()!);
      return respond({ job_id: "j" });
    }
    if (path === "/apps") return respond({ items: [listed ?? current, ...others] });
    if (path === `/apps/${ID}/releases`) return respond({ items: [] });
    if (path === "/backups") return respond({ sets: backupSets, storages: [] });
    if (path.startsWith("/nodes/"))
      return respond({ runtimes: [{ name: "docker", kind: "docker" }] });
    return respond({ items: [] });
  });
});
afterEach(() => vi.unstubAllGlobals());

function navButton(label: string) {
  return [...document.querySelectorAll("nav button")].find((b) =>
    b.textContent?.startsWith(label),
  ) as HTMLButtonElement;
}

function marks() {
  return Object.fromEntries(
    [...document.querySelectorAll("nav button")]
      .map((b) => [
        b.textContent ?? "",
        b.querySelector(".bg-destructive")
          ? "error"
          : b.querySelector(".bg-warning")
            ? "dirty"
            : "",
      ])
      .filter(([, m]) => m),
  );
}

function bar() {
  const el = [...document.querySelectorAll("span, p, div")].find(
    (e) => e.children.length === 0 && /^\d+ unsaved changes?$/.test(e.textContent ?? ""),
  );
  return el?.textContent?.split(" ")[0] ?? "";
}

async function open(hash: string) {
  const screen = await render(<DeployAppPage id={ID} />, { path: `/deploy/${ID}#${hash}` });
  await expect.poll(() => !!navButton("Overview")).toBe(true);
  return screen;
}

describe("deploy app page", () => {
  it("starts clean, marks each edited section and discards back to the server state", async () => {
    await using screen = await open("source");
    await expect.element(screen.getByLabelText("Project root")).toBeVisible();
    expect(marks()).toEqual({});
    expect(bar()).toBe("");

    await screen.getByLabelText("Project root").fill("apps/web");
    await expect.poll(marks).toEqual({ Source: "dirty" });
    expect(bar()).toBe("1");

    navButton("Run").click();
    await screen.getByLabelText("Port").fill("4000");
    await expect.poll(marks).toEqual({ Source: "dirty", Run: "dirty" });
    expect(bar()).toBe("2");

    await screen.getByLabelText("Port").fill("3000");
    await expect.poll(marks).toEqual({ Source: "dirty" });
    expect(bar()).toBe("1");

    await screen.getByRole("button", { name: "Discard" }).click();
    await expect.poll(marks).toEqual({});
    expect(bar()).toBe("");
    navButton("Source").click();
    await expect.element(screen.getByLabelText("Project root")).toHaveValue("");
    expect(puts).toEqual([]);
  });

  it("saves every section in one request with env flags kept and the base stamp", async () => {
    await using screen = await open("variables");
    await screen.getByRole("button", { name: "Variable" }).click();
    await screen.getByLabelText("Name").fill("API_URL");
    await screen.getByLabelText("Value").fill("https://api");
    await screen.getByRole("dialog").getByRole("button", { name: "Apply" }).click();
    await expect.poll(marks).toEqual({ Variables3: "dirty" });

    navButton("Triggers").click();
    await screen.getByRole("tab", { name: "Tag push" }).click();
    await expect.element(screen.getByLabelText("Tag pattern")).toHaveValue("v*");
    await expect.poll(marks).toEqual({ Variables3: "dirty", Triggers: "dirty" });
    await screen.getByRole("tab", { name: "Branch push" }).click();
    await expect.element(screen.getByLabelText("Branch")).toHaveValue("main");
    await expect.poll(marks).toEqual({ Variables3: "dirty" });
    await screen.getByRole("tab", { name: "Tag push" }).click();
    expect(puts).toEqual([]);

    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(() => puts.length).toBe(1);
    const sent = puts[0]!;
    expect(sent.base_updated_at).toBe(STAMP);
    expect(sent.spec.source).toMatchObject({ trigger: "tag", branch: "v*" });
    expect(sent.spec.run.port).toBe(3000);
    expect(sent.env).toEqual([
      expect.objectContaining({ key: "PLAIN", value: "1", preview: true }),
      expect.objectContaining({ key: "SECRET", secret: true, preview: false }),
      expect.objectContaining({ key: "API_URL", value: "https://api" }),
    ]);
    expect(sent.env[1]).not.toHaveProperty("value");
    await expect.poll(bar).toBe("");
    expect(marks()).toEqual({});
  });

  it("puts server field errors on their section and clears them on the next edit", async () => {
    putReply = () =>
      problem(422, { errors: [{ location: "body.spec.run.port", message: "port is taken" }] });
    await using screen = await open("run");
    await screen.getByLabelText("Port").fill("4000");
    navButton("Source").click();
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(marks).toEqual({ Run: "error" });
    await expect.element(screen.getByText("port is taken")).toBeVisible();

    await screen.getByLabelText("Port").fill("4001");
    await expect.poll(marks).toEqual({ Run: "dirty" });
    expect(document.body.textContent).not.toContain("port is taken");
  });

  it("keeps the draft on a stale save and reloads it on demand", async () => {
    putReply = () => problem(409, { code: "stale", detail: "changed elsewhere" });
    await using screen = await open("run");
    await screen.getByLabelText("Port").fill("4000");
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.element(screen.getByText("The app was changed elsewhere")).toBeVisible();
    await expect.element(screen.getByLabelText("Port")).toHaveValue("4000");
    await screen.getByRole("button", { name: "Reload" }).click();
    await expect.element(screen.getByLabelText("Port")).toHaveValue("3000");
    expect(bar()).toBe("");
  });

  it("opens old tab links on their new sections", async () => {
    {
      await using screen = await open("webhook");
      await expect.element(screen.getByText("When to deploy")).toBeVisible();
    }
    {
      await using screen = await open("env");
      await expect.element(screen.getByRole("button", { name: "Paste .env" })).toBeVisible();
    }
  });

  it("shows only activity sections for a preview app", async () => {
    current = app({
      parent_id: "01960000-0000-7000-8000-000000000002",
      preview: { number: 7, branch: "feat", title: "Feat", expires_at: STAMP },
    } as Partial<App>);
    await using _screen = await open("source");
    const items = [...document.querySelectorAll("nav button")].map((b) => b.textContent);
    expect(items).toEqual(["Overview", "Releases", "Build log"]);
    expect(bar()).toBe("");
  });

  it("shows the backups of an app's data only when it has data", async () => {
    const set = (id: string, name: string, sources: object[]) => ({
      id,
      name,
      enabled: true,
      spec: { format: "restic", sources, storages: ["s1"] },
      repos: [{ storage_id: "s1", storage_name: "local", snapshots: 2 }],
    });
    backupSets = [
      set("b1", "volumes", [
        { kind: "volume", runtime: "docker", volume: "ingrest-app-shop-data" },
      ]),
      set("b2", "apps", [{ kind: "path", path: "/srv/apps" }]),
      set("b3", "other", [{ kind: "volume", runtime: "docker", volume: "ingrest-app-shop2-data" }]),
    ];
    const runVolumes = { port: 3000, runtime: "docker", keep: 5 };
    for (const [spec, sets] of [
      [{ run: runVolumes }, null],
      [{ run: { ...runVolumes, volumes: [{ name: "data", path: "/data" }] } }, ["volumes"]],
      [{ build: { builder: "compose", compose_file: "compose.yaml" }, run: runVolumes }, ["apps"]],
    ] as const) {
      current = app();
      current = {
        ...current,
        kind: spec.build?.builder === "compose" ? "compose" : current.kind,
        spec: { ...current.spec, ...spec },
      } as App;
      await using _ = await open("overview");
      if (!sets) {
        expect(navButton("Backups")).toBeUndefined();
        continue;
      }
      navButton("Backups").click();
      await expect.poll(() => navButton("Backups").getAttribute("aria-current")).toBe("page");
      const names = () =>
        [...document.querySelectorAll("main li a")].map((a) => a.textContent).filter(Boolean);
      await vi.waitFor(() => expect(names()).toEqual(sets));
      expect(marks()).toEqual({});
      expect(bar()).toBe("");
      if (current.kind !== "compose") continue;
      navButton("Source").click();
      await expect.poll(() => navButton("Source").getAttribute("aria-current")).toBe("page");
      const image = [...document.querySelectorAll<HTMLButtonElement>("main button")].find(
        (b) => b.textContent === "Registry image",
      )!;
      if (!image.disabled) {
        image.click();
        await vi.waitFor(() => expect(bar()).not.toBe(""));
      }
      navButton("Backups").click();
      await expect.poll(() => navButton("Backups").getAttribute("aria-current")).toBe("page");
      await vi.waitFor(() => expect(names()).toEqual(sets));
    }
  });

  it("opens every section of an image app with no changes", async () => {
    current = app({
      spec: {
        source: { provider: "git", auth: "none", trigger: "webhook" },
        build: { builder: "image", image: "traefik/whoami:v1.11.0" },
        run: {
          runtime: "docker",
          port: 80,
          health_timeout: 60,
          strategy: "zero",
          domain: "whoami.test.lan",
          keep: 3,
          drain: 10,
        },
      },
      env: [],
    } as Partial<App>);
    await using screen = await open("overview");
    const items = [...document.querySelectorAll("nav button")].map((b) => b.textContent);
    expect(items).toEqual([
      "Overview",
      "Releases",
      "Build log",
      "Source",
      "Triggers",
      "Run",
      "Domain",
      "Variables",
    ]);
    for (const label of items) {
      navButton(label!).click();
      await expect.poll(() => navButton(label!).getAttribute("aria-current")).toBe("page");
      expect(marks()).toEqual({});
      expect(bar()).toBe("");
    }
    navButton("Triggers").click();
    await screen.getByRole("tab", { name: "Manual" }).click();
    await expect.poll(marks).toEqual({ Triggers: "dirty" });
    await screen.getByRole("tab", { name: "Webhook" }).click();
    await expect.poll(marks).toEqual({});
  });

  it("keeps the saved draft while the list still holds the old app and saves on top of it", async () => {
    await using screen = await open("run");
    listed = current;
    await screen.getByLabelText("Port").fill("4000");
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(() => puts.length).toBe(1);
    await expect.poll(bar).toBe("");
    await new Promise((r) => setTimeout(r, 200));
    await expect.element(screen.getByLabelText("Port")).toHaveValue("4000");
    expect(marks()).toEqual({});

    await screen.getByLabelText("Port").fill("4001");
    await expect.poll(marks).toEqual({ Run: "dirty" });
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(() => puts.length).toBe(2);
    expect(puts[1]!.base_updated_at).toBe("2026-11-01T11:00:00Z");
    expect(puts[1]!.spec.run.port).toBe(4001);
  });

  it("saves a trusted new host key from the source section", async () => {
    current = app({
      host_key: "ssh-ed25519 OLD",
      spec: {
        source: {
          provider: "git",
          auth: "none",
          url: "ssh://git@git.lan/shop.git",
          trigger: "branch",
          branch: "main",
        },
        build: { builder: "dockerfile", dockerfile: "Dockerfile" },
        run: { port: 3000, runtime: "docker", keep: 5 },
      },
    } as Partial<App>);
    checkReply = (b) =>
      b.host_key === "ssh-ed25519 NEW"
        ? { ok: true, branches: ["main"], tags: [], default: "main", host_key: "ssh-ed25519 NEW" }
        : {
            ok: false,
            error: "host key changed",
            branches: [],
            tags: [],
            host_key: "ssh-ed25519 NEW",
            host_key_changed: true,
          };
    await using screen = await open("source");
    await screen.getByRole("button", { name: "Check access" }).click();
    await expect.poll(() => checks.length).toBe(1);
    expect(checks[0]!.host_key).toBe("ssh-ed25519 OLD");
    expect(marks()).toEqual({});
    await screen.getByRole("button", { name: "Trust the new key" }).click();
    await expect.poll(() => checks.length).toBe(2);
    await expect.poll(marks).toEqual({ Source: "dirty" });
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(() => puts.length).toBe(1);
    expect((puts[0] as Body & { host_key?: string }).host_key).toBe("ssh-ed25519 NEW");
  });

  it("switches a tag app back to the repository default branch", async () => {
    current = app({
      spec: { ...app().spec, source: { ...app().spec.source, trigger: "tag", branch: "v*" } },
    } as Partial<App>);
    await using screen = await open("triggers");
    await expect.element(screen.getByLabelText("Tag pattern")).toHaveValue("v*");
    await screen.getByRole("tab", { name: "Branch push" }).click();
    await expect.poll(() => checks.length).toBe(1);
    await expect.element(screen.getByLabelText("Branch")).toHaveValue("master");
    await expect.poll(marks).toEqual({ Triggers: "dirty" });
    await screen.getByRole("tab", { name: "Tag push" }).click();
    await expect.element(screen.getByLabelText("Tag pattern")).toHaveValue("v*");
    await expect.poll(marks).toEqual({});
  });

  it("asks to save unsaved changes before a deploy or a restart", async () => {
    current = app({ current: { id: "r1", seq: 1, status: "live" } } as unknown as Partial<App>);
    await using screen = await open("run");
    await screen.getByRole("button", { name: "Deploy", exact: true }).click();
    await expect.poll(() => actions).toEqual(["deploy"]);

    navButton("Run").click();
    await screen.getByLabelText("Port").fill("4000");
    await screen.getByRole("button", { name: "Deploy", exact: true }).click();
    await screen.getByRole("alertdialog").getByRole("button", { name: "Cancel" }).click();
    expect(actions).toEqual(["deploy"]);
    expect(puts).toEqual([]);

    navButton("Variables").click();
    await screen.getByRole("button", { name: "Restart" }).click();
    await screen.getByRole("alertdialog").getByRole("button", { name: "Save and restart" }).click();
    await expect.poll(() => actions).toEqual(["deploy", "restart"]);
    expect(puts.length).toBe(1);
    expect(puts[0]!.spec.run.port).toBe(4000);
    await expect.poll(bar).toBe("");
  });

  it("drops the changed-elsewhere warning when the remote settings match again", async () => {
    putReply = () => {
      current = { ...current, updated_at: "2026-11-01T12:00:00Z" };
      return problem(409, { code: "stale", detail: "changed elsewhere" });
    };
    await using screen = await open("run");
    await screen.getByLabelText("Port").fill("4000");
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(() => puts.length).toBe(1);
    await expect
      .poll(() => document.body.textContent?.includes("The app was changed elsewhere"))
      .toBe(false);
    putReply = (b) => {
      current = { ...current, spec: b.spec, updated_at: "2026-11-01T13:00:00Z" };
      return respond(current);
    };
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(() => puts.length).toBe(2);
    expect(puts[1]!.base_updated_at).toBe("2026-11-01T12:00:00Z");
  });

  it("warns about a remote change to a field the form does not show", async () => {
    putReply = () => {
      current = {
        ...current,
        spec: { ...current.spec, run: { ...current.spec.run, extra: 1 } as App["spec"]["run"] },
        updated_at: "2026-11-01T12:00:00Z",
      };
      return problem(409, { code: "stale", detail: "changed elsewhere" });
    };
    await using screen = await open("run");
    await screen.getByLabelText("Port").fill("4000");
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(() => puts.length).toBe(1);
    await new Promise((r) => setTimeout(r, 200));
    await expect.element(screen.getByText("The app was changed elsewhere")).toBeVisible();
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.poll(() => puts.length).toBe(2);
    expect(puts[1]!.base_updated_at).toBe(STAMP);
  });

  it("shows errors of hidden sections on the page", async () => {
    current = app({
      spec: {
        source: { provider: "git", auth: "none", trigger: "webhook" },
        build: { builder: "image", image: "traefik/whoami:v1.11.0" },
        run: { runtime: "docker", port: 80, keep: 3 },
      },
      env: [],
    } as Partial<App>);
    putReply = () =>
      problem(422, { errors: [{ location: "body.spec.build.timeout", message: "too long" }] });
    await using screen = await open("run");
    await screen.getByLabelText("Port").fill("81");
    await screen.getByRole("button", { name: "Save", exact: true }).click();
    await expect.element(screen.getByText("spec.build.timeout: too long")).toBeVisible();
    expect(navButton("Run").getAttribute("aria-current")).toBe("page");
  });
});

const PARENT = "01960000-0000-7000-8000-000000000002";
const BLOG = "01960000-0000-7000-8000-000000000003";
const PR8 = "01960000-0000-7000-8000-000000000004";

function Where() {
  return <output data-testid="where">{useRoute().fullPath}</output>;
}
function where() {
  return document.querySelector("[data-testid=where]")!.textContent;
}
function preview(id: string, n: number) {
  return app({
    id,
    name: `shop-pr-${n}`,
    parent_id: PARENT,
    preview: { number: n, branch: `feat-${n}`, title: "Feat", expires_at: STAMP },
  } as Partial<App>);
}
async function openAt(hash: string) {
  await page.viewport(1440, 900);
  const screen = await render(
    <div className="flex h-[900px] flex-col">
      <Where />
      <DeployAppPage id={ID} />
    </div>,
    { path: `/deploy/${ID}#${hash}` },
  );
  await expect.poll(() => !!navButton("Overview")).toBe(true);
  return screen;
}
function menu() {
  return page
    .getByRole("menuitem")
    .elements()
    .map((i) => i.textContent);
}

describe("deploy app page column", () => {
  it("groups sections, switches between apps without previews and asks before dropping a draft", async () => {
    others = [
      app({ id: BLOG, name: "blog" }),
      app({
        id: PR8,
        name: "shop-pr-8",
        parent_id: ID,
        preview: { number: 8, branch: "x", title: "X", expires_at: STAMP },
      } as Partial<App>),
    ];
    await using screen = await openAt("run");
    const column = screen.container.querySelector<HTMLElement>("[data-slot=entity-column]")!;
    expect(column.getBoundingClientRect().width).toBe(248);
    expect(column.querySelector("nav")).not.toBeNull();
    expect(screen.getByRole("link", { name: "All apps" }).element().getAttribute("href")).toBe(
      "/deploy",
    );
    const headings = [...column.querySelectorAll("nav > span:not([aria-hidden])")].map(
      (h) => h.textContent,
    );
    expect(headings).toEqual(["Activity", "Settings"]);

    await screen.getByRole("button", { name: "Switch app" }).click();
    await expect.poll(menu).toEqual(["shopmain", "blogmain"]);
    await userEvent.keyboard("{Escape}");

    await screen.getByLabelText("Port").fill("4000");
    await expect.poll(marks).toEqual({ Run: "dirty" });
    await screen.getByRole("button", { name: "Switch app" }).click();
    await page.getByRole("menuitem", { name: /blog/ }).click();
    const dialog = page.getByRole("alertdialog");
    await expect.element(dialog.getByText("Leave without saving?")).toBeVisible();
    await dialog.getByRole("button", { name: "Cancel" }).click();
    await expect.element(dialog).not.toBeInTheDocument();
    expect(where()).toBe(`/deploy/${ID}#run`);
    await expect.element(screen.getByLabelText("Port")).toHaveValue("4000");

    await screen.getByRole("button", { name: "Switch app" }).click();
    await page.getByRole("menuitem", { name: /blog/ }).click();
    await dialog.getByRole("button", { name: "Leave" }).click();
    await expect.poll(where).toBe(`/deploy/${BLOG}#run`);
  });

  it("leads a preview back to its app and switches between previews of that app", async () => {
    current = { ...preview(ID, 7) };
    others = [app({ id: PARENT, name: "shop" }), preview(PR8, 8), app({ id: BLOG, name: "blog" })];
    await using screen = await openAt("overview");
    const back = screen.getByRole("link", { name: "shop" });
    expect(back.element().getAttribute("href")).toBe(`/deploy/${PARENT}`);
    await screen.getByRole("button", { name: "Switch app" }).click();
    await expect.poll(menu).toEqual(["shop-pr-8#8", "shop-pr-7#7"]);
    await page.getByRole("menuitem", { name: /shop-pr-8/ }).click();
    await expect.poll(where).toBe(`/deploy/${PR8}#overview`);
  });
});
