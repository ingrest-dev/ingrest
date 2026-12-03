import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import WebServerFiles from "./WebServerFiles";

const files: Record<string, string> = {
  "edge.conf": "main",
  "edge.conf.base": Array.from({ length: 200 }, (_, i) => `base ${i}`).join("\n"),
  "lua.hash": "x",
  "http.d/blog.conf": "server blog",
  "stubs/http.conf": "map",
  "stubs/en/404.html": "not found en",
  "stubs/en/pow.json": "{}",
  "stubs/ru/404.html": "not found ru",
};

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    const body = path.endsWith("/config/versions")
      ? {
          items: [{ id: "v1", current: true, message: "test", created_at: "2026-12-03T10:00:00Z" }],
        }
      : { id: "v1", files };
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
});
afterEach(() => vi.unstubAllGlobals());

it("shows config files as a tree with folders closed until opened", async () => {
  await using screen = await render(<WebServerFiles />);
  const rows = () =>
    [...screen.container.querySelectorAll("nav button")].map(
      (b) => `${b.getAttribute("aria-expanded") ?? "file"}:${b.textContent}`,
    );
  const folder = (name: string) =>
    [...screen.container.querySelectorAll<HTMLElement>("nav button[aria-expanded]")].find(
      (b) => b.textContent === name,
    )!;
  const file = (name: string) =>
    [...screen.container.querySelectorAll<HTMLElement>("nav button:not([aria-expanded])")].find(
      (b) => b.textContent === name,
    )!;
  const steps: { act?: () => void; rows: string[]; shown: string }[] = [
    { rows: ["false:http.d", "false:stubs", "file:edge.conf.base"], shown: "base 0" },
    {
      act: () => folder("stubs").click(),
      rows: [
        "false:http.d",
        "true:stubs",
        "false:en",
        "false:ru",
        "file:http.conf",
        "file:edge.conf.base",
      ],
      shown: "base 0",
    },
    {
      act: () => folder("ru").click(),
      rows: [
        "false:http.d",
        "true:stubs",
        "false:en",
        "true:ru",
        "file:404.html",
        "file:http.conf",
        "file:edge.conf.base",
      ],
      shown: "base 0",
    },
    {
      act: () => file("404.html").click(),
      rows: [
        "false:http.d",
        "true:stubs",
        "false:en",
        "true:ru",
        "file:404.html",
        "file:http.conf",
        "file:edge.conf.base",
      ],
      shown: "not found ru",
    },
    {
      act: () => folder("stubs").click(),
      rows: ["false:http.d", "false:stubs", "file:edge.conf.base"],
      shown: "not found ru",
    },
    {
      act: () => folder("stubs").click(),
      rows: [
        "false:http.d",
        "true:stubs",
        "false:en",
        "true:ru",
        "file:404.html",
        "file:http.conf",
        "file:edge.conf.base",
      ],
      shown: "not found ru",
    },
  ];
  await expect.element(screen.getByText("edge.conf.base", { exact: true }).first()).toBeVisible();
  for (const [i, step] of steps.entries()) {
    step.act?.();
    await expect.poll(rows, { message: `step ${i}` }).toEqual(step.rows);
    await expect.element(screen.getByText(step.shown, { exact: true })).toBeVisible();
    expect(rows().filter((r) => r.startsWith("file:edge.conf")).length, `step ${i}`).toBe(1);
  }
});

it("keeps the tree at the top of its column while the page scrolls", async () => {
  await page.viewport(1280, 800);
  await using screen = await render(
    <>
      <WebServerFiles />
      <div style={{ height: 3000 }} />
    </>,
  );
  await expect.element(screen.getByText("edge.conf.base", { exact: true }).first()).toBeVisible();
  const nav = screen.container.querySelector("nav")!;
  const grid = nav.parentElement!;
  for (const y of [0, 150, 400]) {
    window.scrollTo(0, y);
    await new Promise(requestAnimationFrame);
    expect(nav.getBoundingClientRect().top - grid.getBoundingClientRect().top, `scroll ${y}`).toBe(
      0,
    );
  }
});
