import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { act } from "react";
import { page, userEvent } from "vite-plus/test/browser";
import { findProblems } from "../../../e2e/checks";
import { clickStill } from "../../../test/clickStill";
import type { StackSummary } from "@/api/gen";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import { render } from "../../../test/render";
import StackSheet from "./StackSheet";

const stack: StackSummary = {
  id: "01a00000-0000-7000-8000-0000000000aa",
  name: "shop",
  project: "shop",
  dir: "/srv/stacks/shop",
  file: "compose.yaml",
  managed: true,
  runtime: "docker",
  running: 1,
  services: 1,
  source: "manual",
  state: "running",
};

let locked = true;
let reads = 0;
let broken = false;
let plans = 0;
let planLocked = false;
let planInvalid = false;
let planField = "compose.yaml";
let unapplied = false;
let versionReads = 0;
let diff = "";
let filesHash = "h1";
let afterApply = () => {};
let files = () => [
  { path: "compose.yaml", kind: "compose", content: "services: {}\n" },
  { path: ".env", kind: "env", content: "A=1\n" },
];
const bodies: { path: string; body: unknown }[] = [];

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" },
  });
}

beforeEach(() => {
  locked = true;
  reads = 0;
  broken = false;
  plans = 0;
  planLocked = false;
  planInvalid = false;
  planField = "compose.yaml";
  unapplied = false;
  diff = "";
  filesHash = "h1";
  afterApply = () => {};
  files = () => [
    { path: "compose.yaml", kind: "compose", content: "services: {}\n" },
    { path: ".env", kind: "env", content: "A=1\n" },
  ];
  bodies.length = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "POST") bodies.push({ path, body: await input.clone().json() });
    if (path.endsWith("/files")) {
      reads++;
      if (broken) return respond({ status: 500, detail: "disk failed" }, 500);
      if (locked) return respond({ status: 403, code: "sudo_required", detail: "confirm" }, 403);
      return respond({
        files: files(),
        setup: { files: [stack.file], env_files: [], profiles: [] },
        hash: filesHash,
      });
    }
    if (path.endsWith("/versions"))
      return respond({
        items: [
          {
            id: "v1",
            actor: "disk",
            note: "",
            status: "applied",
            created_at: "2026-11-29T10:00:00Z",
          },
        ],
      });
    if (path.includes("/versions/")) {
      versionReads++;
      return respond({
        id: "v1",
        actor: "disk",
        note: "",
        status: "applied",
        created_at: "2026-11-29T10:00:00Z",
        files: [
          { path: "override.yml", kind: "compose", content: "old override\n" },
          { path: "gone.env", kind: "env", content: "X=1\n" },
        ],
      });
    }
    if (path.endsWith("/apply")) {
      const { base } = bodies.at(-1)!.body as { base: string };
      if (base !== filesHash)
        return respond(
          { status: 409, code: "stale", detail: "stack files changed since they were loaded" },
          409,
        );
      afterApply();
      return respond({ job_id: "j1", status: "queued" }, 202);
    }
    if (path.startsWith("/jobs/"))
      return respond({ id: "j1", kind: "stacks.apply", status: "running", lines: [] });
    if (path.endsWith("/plan")) {
      plans++;
      if (planLocked)
        return respond({ status: 403, code: "sudo_required", detail: "confirm" }, 403);
      return respond({
        base: "h1",
        changes: diff ? 1 : 0,
        diff,
        images: [],
        owners: [],
        services: [],
        valid: !planInvalid,
        error: planInvalid ? "bad compose" : undefined,
        field: planInvalid ? planField : undefined,
        warnings: [],
      });
    }
    if (path === `/stacks/${stack.id}`) return respond({ ...stack, items: [], unapplied });
    return respond({ items: [] });
  });
});
afterEach(() => vi.unstubAllGlobals());

it("asks for sudo once to read the files, keeps a lock after cancel and never asks on a background refresh", async () => {
  await page.viewport(1440, 900);
  const prompts: boolean[] = [];
  let answer = false;
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    prompts.push(answer);
    if (answer) locked = false;
    queueMicrotask(() => sudoDone(answer));
  });
  try {
    await using screen = await render(<StackSheet stack={stack} open />);
    await expect.poll(() => prompts).toEqual([false]);
    await screen.getByRole("tab", { name: "compose.yaml" }).click();
    await expect.element(screen.getByText(/they may hold passwords/)).toBeVisible();
    expect(reads).toBe(1);

    answer = true;
    await screen.getByRole("button", { name: "Confirm" }).click();
    await expect.element(screen.getByText(/they may hold passwords/)).not.toBeInTheDocument();
    expect(prompts).toEqual([false, true]);
    expect(reads).toBe(2);

    locked = true;
    await act(() => screen.client.invalidateQueries({ queryKey: ["stack-files"] }));
    expect(reads).toBe(3);
    expect(prompts).toEqual([false, true]);
    expect(document.querySelector("[role=dialog] [data-slot=alert]")).toBeNull();
    await expect.element(screen.getByText("services: {}")).toBeVisible();
    await expect.poll(() => plans).toBeGreaterThan(0);
    await expect.element(screen.getByRole("button", { name: "Plan and apply" })).toBeEnabled();

    broken = true;
    await act(() => screen.client.invalidateQueries({ queryKey: ["stack-files"] }));
    await expect.element(screen.getByText("disk failed")).toBeVisible();
    expect(prompts).toEqual([false, true]);
  } finally {
    stop();
  }
});

it("stops planning in the background after a declined sudo prompt and asks again on Plan and apply", async () => {
  await page.viewport(1440, 900);
  locked = false;
  const prompts: boolean[] = [];
  let answer = false;
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    prompts.push(answer);
    if (answer) planLocked = false;
    queueMicrotask(() => sudoDone(answer));
  });
  try {
    await using screen = await render(<StackSheet stack={stack} open />);
    const apply = screen.getByRole("button", { name: "Plan and apply" });
    await expect.element(apply).toBeEnabled();
    expect(prompts).toEqual([]);

    planLocked = true;
    diff = "+x";
    await screen.getByRole("tab", { name: ".env" }).click();
    const env = screen.getByLabelText(".env", { exact: true });
    await env.fill("A=2\n");
    await expect.poll(() => prompts).toEqual([false]);
    await expect.element(apply).toBeEnabled();
    const planned = plans;

    await env.fill("A=3\n");
    await new Promise((r) => setTimeout(r, 700));
    expect(prompts).toEqual([false]);
    expect(plans).toBe(planned);

    answer = true;
    await apply.click();
    await expect.poll(() => prompts).toEqual([false, true]);
    await expect.element(screen.getByLabelText("Version note")).toBeVisible();
    await expect
      .element(
        page.getByRole("dialog", { name: "Apply shop" }).getByRole("button", { name: "Apply" }),
      )
      .toBeEnabled();
  } finally {
    stop();
  }
});

it("closes the apply dialog on a declined prompt and shows plan errors in it after a grant", async () => {
  await page.viewport(1440, 900);
  locked = false;
  const prompts: boolean[] = [];
  let answer = false;
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    prompts.push(answer);
    if (answer) planLocked = false;
    queueMicrotask(() => sudoDone(answer));
  });
  try {
    await using screen = await render(<StackSheet stack={stack} open />);
    const apply = screen.getByRole("button", { name: "Plan and apply" });
    await expect.element(apply).toBeEnabled();

    planLocked = true;
    diff = "+x";
    await screen.getByRole("tab", { name: ".env" }).click();
    await screen.getByLabelText(".env", { exact: true }).fill("A=2\n");
    await expect.poll(() => prompts).toEqual([false]);
    await screen.getByRole("tab", { name: /^Changes/ }).click();
    await expect.element(screen.getByText("Planning needs sudo: use Plan and apply")).toBeVisible();

    await apply.click();
    await expect.poll(() => prompts).toEqual([false, false]);
    await expect.poll(() => page.getByRole("dialog", { name: "Apply shop" }).query()).toBeNull();
    await expect.element(apply).toBeEnabled();

    answer = true;
    planInvalid = true;
    await apply.click();
    await expect.poll(() => prompts).toEqual([false, false, true]);
    const dialog = page.getByRole("dialog", { name: "Apply shop" });
    await expect.poll(() => dialog.query()?.textContent).toContain("bad compose");
    await expect.element(dialog.getByRole("button", { name: "Apply" })).toBeDisabled();
  } finally {
    stop();
  }
});

for (const width of [1440, 414])
  it(`keeps focus rings in the apply dialog whole at ${width} px`, async () => {
    await page.viewport(width, 900);
    locked = false;
    diff = Array.from({ length: 120 }, (_, i) => `+line ${i}`).join("\n");
    await using screen = await render(<StackSheet stack={stack} open />);
    const apply = screen.getByRole("button", { name: "Plan and apply" });
    await expect.element(apply).toBeEnabled();
    await apply.click();
    const note = screen.getByLabelText("Version note");
    await expect.element(note).toBeVisible();
    await expect
      .poll(
        () =>
          document
            .getAnimations()
            .filter(
              (a) =>
                a.playState === "running" &&
                a.timeline === document.timeline &&
                a.effect?.getTiming().iterations !== Infinity,
            ).length,
      )
      .toBe(0);
    expect(findProblems().filter((p) => p.startsWith("focus ring"))).toEqual([]);
  });

it("shows no stray count in the apply dialog of unchanged files", async () => {
  await page.viewport(1440, 900);
  locked = false;
  await using screen = await render(<StackSheet stack={stack} open />);
  const apply = screen.getByRole("button", { name: "Plan and apply" });
  await expect.element(apply).toBeEnabled();
  await apply.click();
  await expect.element(screen.getByText(/only docker compose up will run/)).toBeVisible();
  const dialog = page.getByRole("dialog", { name: "Apply shop" }).element();
  const texts = [...dialog.querySelectorAll("*")]
    .flatMap((el) => [...el.childNodes])
    .filter((n) => n.nodeType === Node.TEXT_NODE)
    .map((n) => n.textContent?.trim());
  expect(texts).not.toContain("0");
});

it("edits every file of a stack in its own tab and sends them all in order", async () => {
  await page.viewport(1440, 900);
  locked = false;
  files = () => [
    { path: "docker-compose.yml", kind: "compose", content: "services:\n  web: {image: nginx}\n" },
    { path: "override.yml", kind: "compose", content: "services: {}\n" },
    { path: "apps/api/.env", kind: "env", content: "TAG=1\n" },
    { path: ".env", kind: "env", content: "" },
  ];
  await using screen = await render(
    <StackSheet stack={{ ...stack, file: "docker-compose.yml" }} open />,
  );
  const apply = screen.getByRole("button", { name: "Plan and apply" });
  await expect.element(apply).toBeEnabled();
  const tabs = () =>
    [...document.querySelectorAll("[role=tab]")].map((el) => el.textContent?.trim() ?? "");
  expect(tabs()).toEqual([
    "Services1",
    "docker-compose.yml",
    "override.yml",
    "apps/api/.env",
    ".env",
    "Changes",
    "History1",
  ]);
  const sentFiles = () => {
    const last = bodies.filter((b) => b.path.endsWith("/plan")).at(-1);
    return (last?.body as { files: { path: string; content: string }[] } | undefined)?.files;
  };

  await screen.getByRole("tab", { name: "apps/api/.env" }).click();
  await screen.getByLabelText("apps/api/.env", { exact: true }).fill("TAG=2\n");
  await expect
    .poll(() => sentFiles()?.map((f) => `${f.path}=${f.content}`))
    .toEqual([
      "docker-compose.yml=services:\n  web: {image: nginx}\n",
      "override.yml=services: {}\n",
      "apps/api/.env=TAG=2\n",
      ".env=",
    ]);

  planInvalid = true;
  planField = "override.yml";
  await screen.getByRole("tab", { name: "override.yml" }).click();
  await screen.getByLabelText("override.yml", { exact: true }).fill("services: [\n");
  await expect
    .poll(() => document.querySelector("[role=tab][aria-selected=true] svg") !== null)
    .toBe(true);
  expect(
    [...document.querySelectorAll("[role=tab]")].filter((el) => el.querySelector("svg")).length,
  ).toBe(1);

  await screen.getByRole("tab", { name: /^History/ }).click();
  await screen.getByTitle("Load this version into the editor").click();
  await expect
    .poll(() => sentFiles()?.map((f) => `${f.path}=${f.content}`))
    .toEqual([
      "docker-compose.yml=services:\n  web: {image: nginx}\n",
      "override.yml=old override\n",
      "apps/api/.env=TAG=2\n",
      ".env=",
    ]);

  planInvalid = false;
  await screen.getByRole("tab", { name: "override.yml" }).click();
  await screen.getByLabelText("override.yml", { exact: true }).fill("services: {}\n");
  await apply.click();
  const dialog = page.getByRole("dialog", { name: "Apply shop" });
  await expect.element(dialog.getByRole("button", { name: "Apply" })).toBeEnabled();
  await dialog.getByRole("button", { name: "Apply" }).click();
  await expect.poll(() => bodies.some((b) => b.path.endsWith("/apply"))).toBe(true);
  const sent = bodies.find((b) => b.path.endsWith("/apply"))!.body as {
    files: { path: string; content: string }[];
    base: string;
  };
  expect(sent.base).toBe("h1");
  expect(sent.files.map((f) => f.path)).toEqual([
    "docker-compose.yml",
    "override.yml",
    "apps/api/.env",
    ".env",
  ]);
  expect(sent.files[2].content).toBe("TAG=2\n");
});

it("says when the files on disk are not applied and names versions read from disk", async () => {
  await page.viewport(1440, 900);
  locked = false;
  unapplied = true;
  await using screen = await render(<StackSheet stack={stack} open />);
  await expect.element(screen.getByText(/The files on disk are not applied/)).toBeVisible();
  await screen.getByRole("tab", { name: /^History/ }).click();
  await expect.element(screen.getByText("Changed on disk")).toBeVisible();
  unapplied = false;
  await act(() => screen.client.invalidateQueries({ queryKey: ["stack", stack.id] }));
  await expect
    .element(screen.getByText(/The files on disk are not applied/))
    .not.toBeInTheDocument();
});

it("loads nothing from a version with none of the current files", async () => {
  await page.viewport(1440, 900);
  locked = false;
  await using screen = await render(<StackSheet stack={stack} open />);
  await expect.element(screen.getByRole("button", { name: "Plan and apply" })).toBeEnabled();
  await screen.getByRole("tab", { name: /^History/ }).click();
  const reads = versionReads;
  await screen.getByTitle("Load this version into the editor").click();
  await expect.poll(() => versionReads).toBe(reads + 1);
  await new Promise((r) => setTimeout(r, 200));
  await expect
    .element(screen.getByRole("tab", { name: /^History/ }))
    .toHaveAttribute("aria-selected", "true");
});

it("keeps an unsaved edit on its file when the stack gets another file from disk", async () => {
  await page.viewport(1440, 900);
  locked = false;
  await using screen = await render(<StackSheet stack={stack} open />);
  await expect.element(screen.getByRole("button", { name: "Plan and apply" })).toBeEnabled();
  await screen.getByRole("tab", { name: ".env" }).click();
  await screen.getByLabelText(".env", { exact: true }).fill("A=9\n");
  files = () => [
    { path: "compose.yaml", kind: "compose", content: "services: {}\n" },
    { path: "override.yml", kind: "compose", content: "services: {}\n" },
    { path: ".env", kind: "env", content: "A=1\n" },
  ];
  await act(() => screen.client.invalidateQueries({ queryKey: ["stack-files"] }));
  await expect.element(screen.getByRole("tab", { name: "override.yml" })).toBeVisible();
  await expect
    .poll(() => {
      const last = bodies.filter((b) => b.path.endsWith("/plan")).at(-1)?.body as
        | { files: { path: string; content: string }[] }
        | undefined;
      return last?.files.map((f) => `${f.path}=${f.content}`);
    })
    .toEqual(["compose.yaml=services: {}\n", "override.yml=services: {}\n", ".env=A=9\n"]);
});

it("takes a disk change of an untouched file while another file has an unsaved edit", async () => {
  await page.viewport(1440, 900);
  locked = false;
  await using screen = await render(<StackSheet stack={stack} open />);
  await expect.element(screen.getByRole("button", { name: "Plan and apply" })).toBeEnabled();
  const sent = () => {
    const last = bodies.filter((b) => b.path.endsWith("/plan")).at(-1)?.body as
      | { files: { path: string; content: string }[] }
      | undefined;
    return last?.files.map((f) => `${f.path}=${f.content}`);
  };
  await screen.getByRole("tab", { name: ".env" }).click();
  await screen.getByLabelText(".env", { exact: true }).fill("A=9\n");
  await expect.poll(sent).toEqual(["compose.yaml=services: {}\n", ".env=A=9\n"]);
  files = () => [
    { path: "compose.yaml", kind: "compose", content: "services:\n  web: {image: nginx}\n" },
    { path: ".env", kind: "env", content: "A=1\n" },
  ];
  await act(() => screen.client.invalidateQueries({ queryKey: ["stack-files"] }));
  await expect
    .poll(sent)
    .toEqual(["compose.yaml=services:\n  web: {image: nginx}\n", ".env=A=9\n"]);
});

it("refuses to save an edit over a disk change of the same file, reset takes the disk", async () => {
  await page.viewport(1440, 900);
  locked = false;
  await using screen = await render(<StackSheet stack={stack} open />);
  await expect.element(screen.getByRole("button", { name: "Plan and apply" })).toBeEnabled();
  const sent = () =>
    (
      bodies.filter((b) => b.path.endsWith("/plan")).at(-1)?.body as
        | { files: { path: string; content: string }[] }
        | undefined
    )?.files.map((f) => `${f.path}=${f.content}`);
  await screen.getByRole("tab", { name: ".env" }).click();
  await screen.getByLabelText(".env", { exact: true }).fill("A=9\n");
  await expect.poll(sent).toEqual(["compose.yaml=services: {}\n", ".env=A=9\n"]);
  files = () => [
    { path: "compose.yaml", kind: "compose", content: "services: {}\n" },
    { path: ".env", kind: "env", content: "A=2\n" },
  ];
  filesHash = "h2";
  await act(() => screen.client.invalidateQueries({ queryKey: ["stack-files"] }));
  await expect.poll(() => reads).toBeGreaterThan(1);
  const planned = plans;
  await expect.poll(() => plans).toBeGreaterThan(planned);
  expect(sent()).toEqual(["compose.yaml=services: {}\n", ".env=A=9\n"]);
  await expect.element(screen.getByText(/A file you are editing changed on disk/)).toBeVisible();
  await screen.getByRole("button", { name: "Plan and apply" }).click();
  const dialog = page.getByRole("dialog", { name: "Apply shop" });
  await expect.element(dialog.getByRole("button", { name: "Apply" })).toBeEnabled();
  await dialog.getByRole("button", { name: "Apply" }).click();
  await expect
    .element(dialog.getByText("stack files changed since they were loaded"))
    .toBeVisible();
  const applied = bodies.filter((b) => b.path.endsWith("/apply")).at(-1)!.body as { base: string };
  expect(applied.base).toBe("h1");
  await userEvent.keyboard("{Escape}");
  await expect.poll(() => dialog.query()).toBeNull();
  await screen.getByRole("button", { name: "Reset" }).click();
  await expect.poll(sent).toEqual(["compose.yaml=services: {}\n", ".env=A=2\n"]);
  await expect
    .poll(() => screen.getByText(/A file you are editing changed on disk/).query())
    .toBeNull();
});

it("applies a second edit right after an apply against the saved files", async () => {
  await page.viewport(1440, 900);
  locked = false;
  await using screen = await render(<StackSheet stack={stack} open />);
  await expect.element(screen.getByRole("button", { name: "Plan and apply" })).toBeEnabled();
  const applies = () => bodies.filter((b) => b.path.endsWith("/apply"));
  const applyOnce = async (content: string) => {
    await screen.getByRole("tab", { name: ".env" }).click();
    await screen.getByLabelText(".env", { exact: true }).fill(content);
    await screen.getByRole("button", { name: "Plan and apply" }).click();
    const dialog = page.getByRole("dialog", { name: "Apply shop" });
    await expect.element(dialog.getByRole("button", { name: "Apply" })).toBeEnabled();
    const before = applies().length;
    await dialog.getByRole("button", { name: "Apply" }).click();
    await expect.poll(() => applies().length).toBeGreaterThan(before);
    return dialog;
  };
  afterApply = () => {
    files = () => [
      { path: "compose.yaml", kind: "compose", content: "services: {}\n" },
      { path: ".env", kind: "env", content: "A=9\n" },
    ];
    filesHash = "h2";
  };
  const dialog = await applyOnce("A=9\n");
  await expect.poll(() => reads).toBeGreaterThan(1);
  await userEvent.keyboard("{Escape}");
  await expect.poll(() => dialog.query()).toBeNull();
  await applyOnce("A=8\n");
  expect((applies().at(-1)!.body as { base: string }).base).toBe("h2");
});

it("keeps an unsaved edit when its file disappears from disk", async () => {
  await page.viewport(1440, 900);
  locked = false;
  await using screen = await render(<StackSheet stack={stack} open />);
  await expect.element(screen.getByRole("button", { name: "Plan and apply" })).toBeEnabled();
  const sent = () =>
    (
      bodies.filter((b) => b.path.endsWith("/plan")).at(-1)?.body as
        | { files: { path: string; content: string }[] }
        | undefined
    )?.files.map((f) => `${f.path}=${f.content}`);
  await screen.getByRole("tab", { name: ".env" }).click();
  await screen.getByLabelText(".env", { exact: true }).fill("A=9\n");
  await expect.poll(sent).toEqual(["compose.yaml=services: {}\n", ".env=A=9\n"]);
  files = () => [{ path: "compose.yaml", kind: "compose", content: "services: {}\n" }];
  filesHash = "h2";
  await act(() => screen.client.invalidateQueries({ queryKey: ["stack-files"] }));
  await expect.poll(() => reads).toBeGreaterThan(1);
  const planned = plans;
  await expect.poll(() => plans).toBeGreaterThan(planned);
  expect(sent()).toEqual(["compose.yaml=services: {}\n", ".env=A=9\n"]);
});

it("takes the disk files once a clashing edit is undone by hand or matches the disk", async () => {
  await page.viewport(1440, 900);
  locked = false;
  await using screen = await render(<StackSheet stack={stack} open />);
  await expect.element(screen.getByRole("button", { name: "Plan and apply" })).toBeEnabled();
  const sent = () =>
    (
      bodies.filter((b) => b.path.endsWith("/plan")).at(-1)?.body as
        | { files: { path: string; content: string }[] }
        | undefined
    )?.files.map((f) => `${f.path}=${f.content}`);
  const banner = () => screen.getByText(/A file you are editing changed on disk/).query();
  await screen.getByRole("tab", { name: ".env" }).click();
  const env = screen.getByLabelText(".env", { exact: true });
  await env.fill("A=9\n");
  await expect.poll(sent).toEqual(["compose.yaml=services: {}\n", ".env=A=9\n"]);
  files = () => [
    { path: "compose.yaml", kind: "compose", content: "services: {}\n" },
    { path: ".env", kind: "env", content: "A=2\n" },
  ];
  filesHash = "h2";
  await act(() => screen.client.invalidateQueries({ queryKey: ["stack-files"] }));
  await expect.poll(banner).not.toBeNull();
  await env.fill("A=1\n");
  await expect.poll(sent).toEqual(["compose.yaml=services: {}\n", ".env=A=2\n"]);
  await expect.poll(banner).toBeNull();
  await env.fill("A=3\n");
  files = () => [
    { path: "compose.yaml", kind: "compose", content: "services: {}\n" },
    { path: ".env", kind: "env", content: "A=3\n" },
  ];
  filesHash = "h3";
  await act(() => screen.client.invalidateQueries({ queryKey: ["stack-files"] }));
  await expect.poll(() => reads).toBeGreaterThan(2);
  await expect.poll(banner).toBeNull();
  await screen.getByRole("button", { name: "Plan and apply" }).click();
  const dialog = page.getByRole("dialog", { name: "Apply shop" });
  await expect.element(dialog.getByRole("button", { name: "Apply" })).toBeEnabled();
  await dialog.getByRole("button", { name: "Apply" }).click();
  await expect.poll(() => bodies.filter((b) => b.path.endsWith("/apply")).length).toBe(1);
  expect(
    (bodies.filter((b) => b.path.endsWith("/apply")).at(-1)!.body as { base: string }).base,
  ).toBe("h3");
});

it("imports one directory of a shared compose project under its own name", async () => {
  await page.viewport(1440, 900);
  const external: StackSummary = {
    name: "index",
    project: "index",
    shared_with: ["/srv/sites/id/index"],
    dir: "/srv/sites/rivergo/index",
    file: "docker-compose.yml",
    managed: false,
    runtime: "docker",
    running: 7,
    services: 7,
    source: "external",
    state: "running",
  };
  const fetched = globalThis.fetch;
  vi.stubGlobal("fetch", async (input: Request) => {
    if (new URL(input.url).pathname.endsWith("/stacks/import")) {
      bodies.push({ path: "/stacks/import", body: await input.clone().json() });
      return respond(
        {
          ...stack,
          id: "01a00000-0000-7000-8000-0000000000bb",
          name: "river",
          project: "index",
          items: [],
        },
        201,
      );
    }
    return fetched(input);
  });
  const imported: string[] = [];
  await using screen = await render(
    <StackSheet stack={external} open onImported={(id) => imported.push(id)} />,
  );
  await expect.element(screen.getByText(/also runs from \/srv\/sites\/id\/index/)).toBeVisible();
  const name = screen.getByLabelText("Stack name");
  await expect.element(name).toHaveValue("rivergo");
  await name.fill("river");
  await screen.getByRole("button", { name: "Import" }).click();
  await expect.poll(() => imported).toEqual(["01a00000-0000-7000-8000-0000000000bb"]);
  expect(bodies.find((b) => b.path === "/stacks/import")?.body).toEqual({
    name: "index",
    runtime: "docker",
    dir: "/srv/sites/rivergo/index",
    stack_name: "river",
  });
});

it("keeps a stack of a shared compose project read-only until it is separated", async () => {
  await page.viewport(1440, 900);
  locked = false;
  const joint: StackSummary = { ...stack, name: "river", project: "index" };
  const fetched = globalThis.fetch;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === `/stacks/${stack.id}`)
      return respond({ ...joint, shared: true, shared_with: ["/srv/sites/id/index"], items: [] });
    if (path.endsWith("/separation"))
      return respond({
        project: "index",
        name: "river",
        diff: "--- a/compose.yaml\n+++ b/compose.yaml\n+name: river\n",
        volumes: ["index_data"],
        notes: ["The containers of /srv/stacks/shop are removed and created again."],
      });
    if (path.endsWith("/separate")) {
      bodies.push({ path, body: null });
      return respond({ job_id: "j2", status: "queued" }, 202);
    }
    if (path.startsWith("/jobs/"))
      return respond({ id: "j2", kind: "stacks.separate", status: "running", lines: [] });
    return fetched(input);
  });
  await using screen = await render(<StackSheet stack={joint} open />);
  await expect.element(screen.getByText(/also runs from \/srv\/sites\/id\/index/)).toBeVisible();
  await expect.element(screen.getByRole("button", { name: "Separate" })).toBeVisible();
  expect(document.body.textContent).not.toContain("Plan and apply");
  await screen.getByRole("tab", { name: "compose.yaml" }).click();
  await expect.element(screen.getByText("services: {}")).toBeVisible();
  await expect
    .poll(() => document.querySelector(".cm-content")?.getAttribute("contenteditable"))
    .toBe("false");
  expect(plans).toBe(0);

  await screen.getByRole("button", { name: "Actions" }).click();
  await clickStill(page.getByRole("menuitem", { name: "Delete stack" }));
  const confirm = page.getByRole("alertdialog");
  await expect.element(confirm.getByText(/containers keep running/)).toBeVisible();
  expect(document.body.textContent).not.toContain("Remove the directory");
  expect(document.body.textContent).not.toContain("Also remove the stack volumes");
  await clickStill(confirm.getByRole("button", { name: "Cancel" }));
  await expect.element(confirm).not.toBeInTheDocument();

  await screen.getByRole("button", { name: "Separate" }).click();
  const dialog = page.getByRole("dialog", { name: "Separate river from compose project index" });
  await expect.element(dialog.getByText("index_data")).toBeVisible();
  await expect.element(dialog.getByText(/are removed and created again/)).toBeVisible();
  await clickStill(dialog.getByRole("button", { name: "Separate" }));
  await expect.poll(() => bodies.filter((b) => b.path.endsWith("/separate")).length).toBe(1);
  await expect
    .poll(() =>
      [...dialog.element().querySelectorAll("[data-slot=dialog-footer] button")].map(
        (b) => b.textContent,
      ),
    )
    .toEqual(["Close"]);
  expect(findProblems()).toEqual([]);
});
