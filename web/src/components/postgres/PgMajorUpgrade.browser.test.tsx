import { beforeEach, expect, it, vi } from "vite-plus/test";
import type { PgInstance, PgMajorCheck } from "@/api/gen";
import { render } from "../../../test/render";
import PgMajorUpgrade from "./PgMajorUpgrade";

const ID = "01960000-0000-7000-8000-0000000000cc";
const instance = {
  id: ID,
  name: "main",
  kind: "managed",
  major: 18,
  state: "running",
  majors: [19],
} as unknown as PgInstance;
let check: PgMajorCheck;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function base(): PgMajorCheck {
  return {
    from: 18,
    to: 19,
    image: "postgres:19.0",
    data_size: 1 << 20,
    free: 1 << 30,
    needed: 2 << 20,
    extensions: ["pg_trgm"],
    pitr: false,
    problems: [],
  };
}

beforeEach(() => {
  check = base();
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === `/postgres/${ID}/major-upgrade`) return respond(check);
    return respond({ items: [] });
  });
});

async function openCheck() {
  const screen = await render(<PgMajorUpgrade instance={instance} />);
  await screen.getByRole("button", { name: "Upgrade to 19" }).click();
  const dialog = screen.getByRole("dialog");
  await expect.element(dialog.getByText("Extensions: pg_trgm", { exact: false })).toBeVisible();
  return { screen, dialog };
}

it("opens the check of an older node without notes", async () => {
  const { screen, dialog } = await openCheck();
  await using _ = screen;
  await expect.element(dialog.getByRole("button", { name: "Upgrade to 19" })).toBeEnabled();
});

it("lists what changes with the new major", async () => {
  check.notes = ["JIT is off by default in PostgreSQL 19; turn on jit for heavy analytic queries"];
  const { screen, dialog } = await openCheck();
  await using _ = screen;
  await expect.element(dialog.getByText(check.notes[0]!)).toBeVisible();
  await expect.element(dialog.getByRole("button", { name: "Upgrade to 19" })).toBeEnabled();
});

it("blocks the upgrade while replicas follow the instance", async () => {
  check.problems = [
    "replicas follow this instance and cannot follow a new major: remove them first and add them again after the upgrade",
  ];
  const { screen, dialog } = await openCheck();
  await using _ = screen;
  await expect.element(dialog.getByText(check.problems[0]!)).toBeVisible();
  await expect.element(dialog.getByRole("button", { name: "Upgrade to 19" })).toBeDisabled();
});
