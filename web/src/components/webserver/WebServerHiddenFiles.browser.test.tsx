import { afterEach, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import type { EdgeFiles } from "@/api/gen";
import { render } from "../../../test/render";
import WebServerHiddenFiles from "./WebServerHiddenFiles";

afterEach(() => vi.unstubAllGlobals());

const groups = [
  { key: "dotfiles", on: true, dots: true, patterns: [] },
  { key: "agents", on: true, patterns: ["CLAUDE.md", "AGENTS.md"] },
  { key: "docs", on: false, patterns: ["README*"] },
];

function serve(
  state: { files: EdgeFiles },
  puts: { dryRun: boolean; body: EdgeFiles }[],
  fail?: unknown,
) {
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (!url.pathname.endsWith("/webserver/files")) return Response.json({ items: [] });
    if (input.method === "GET") return Response.json({ ...state.files, groups });
    const dryRun = url.searchParams.get("dry_run") === "true";
    const body = (await input.json()) as EdgeFiles;
    puts.push({ dryRun, body });
    if (fail) return Response.json(fail, { status: 422 });
    if (!dryRun) state.files = body;
    return Response.json({
      dry_run: dryRun,
      diff: "+    disable_symlinks on from=$document_root;",
    });
  });
}

it("sends only group changes and keeps the form in step with the server", async () => {
  const state = { files: { hidden: {}, symlinks: "owner" } as EdgeFiles };
  const puts: { dryRun: boolean; body: EdgeFiles }[] = [];
  serve(state, puts);
  await using screen = await render(<WebServerHiddenFiles />);
  const check = screen.getByRole("button", { name: "Check and apply" });
  const discard = screen.getByRole("button", { name: "Discard" });
  const docs = screen.getByRole("switch", { name: "README and licenses" });
  const agents = screen.getByRole("switch", { name: "AI agent files" });
  const apply = async () => {
    await check.click();
    await screen.getByRole("button", { name: "Apply" }).click();
    await expect.poll(() => document.querySelector("[role=dialog]")).toBeNull();
    await expect.element(check).toBeDisabled();
  };

  await expect.element(docs).not.toBeChecked();
  await expect.element(agents).toBeChecked();
  await expect.element(check).toBeDisabled();

  await expect.element(discard).not.toBeInTheDocument();
  await docs.click();
  await expect.element(check).toBeEnabled();
  await expect.element(discard).toBeEnabled();
  await docs.click();
  await expect.element(check).toBeDisabled();
  await expect.element(discard).not.toBeInTheDocument();

  await docs.click();
  await agents.click();
  await userEvent.click(screen.getByRole("textbox", { name: "Own patterns" }));
  await userEvent.keyboard("*.csv{Enter}");
  await userEvent.click(screen.getByRole("tab", { name: "None" }));
  await apply();
  expect(state.files).toEqual({
    hidden: { groups: { agents: false, docs: true }, extra: ["*.csv"] },
    symlinks: "strict",
  });
  await expect.element(docs).toBeChecked();
  await expect.element(discard).not.toBeInTheDocument();

  await docs.click();
  await agents.click();
  await screen.getByRole("switch", { name: "Hide service files" }).click();
  await expect.element(docs).toBeDisabled();
  await apply();
  expect(state.files).toEqual({ hidden: { off: true, extra: ["*.csv"] }, symlinks: "strict" });
  expect(puts.map((p) => p.dryRun)).toEqual([true, false, true, false]);
});

it("shows a bad own pattern next to the field", async () => {
  const puts: { dryRun: boolean; body: EdgeFiles }[] = [];
  serve({ files: { hidden: {}, symlinks: "owner" } as EdgeFiles }, puts, {
    status: 422,
    title: "Unprocessable Entity",
    errors: [{ location: "body.hidden.extra[1]", message: "one * at most" }],
  });
  await using screen = await render(<WebServerHiddenFiles />);
  await userEvent.click(screen.getByRole("textbox", { name: "Own patterns" }));
  await userEvent.keyboard("ok.txt{Enter}a*b*{Enter}");
  await screen.getByRole("button", { name: "Check and apply" }).click();
  await expect.element(screen.getByText("a*b*: one * at most")).toBeVisible();
  expect(document.querySelector("[role=dialog]")).toBeNull();
  expect(puts).toHaveLength(1);
});
