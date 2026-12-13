import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { enableMapSet } from "immer";
import { act, render } from "../../test/render";
import ContainersPage from "./ContainersPage";
import { LOCAL_NODE, NODE_HEADER, setCurrentNode } from "@/composables/node";

function container(name: string, system = false) {
  return {
    id: `id-${name}`,
    name,
    image: `example/${name}:1`,
    image_id: `sha256:${name}`,
    state: "running",
    status: "Up 2 hours",
    runtime: "docker",
    created_at: "2026-11-01T00:00:00Z",
    started_at: "2026-12-01T00:00:00Z",
    exit_code: 0,
    host_network: false,
    networks: [],
    ports: [],
    recent_dies: 0,
    restart_count: 0,
    restart_loop: false,
    ...(system ? { system: true, role: "edge" } : {}),
  };
}

enableMapSet();

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (path === "/containers")
      return new Response(
        JSON.stringify({
          items: [container("ingrest-edge", true), container("app-1"), container("app-2")],
        }),
        { headers: { "Content-Type": "application/json" } },
      );
    if (path.startsWith("/egress") || path.startsWith("/outbound"))
      return new Response(
        JSON.stringify({ dns: { enabled: false }, connections: { enabled: false } }),
        { headers: { "Content-Type": "application/json" } },
      );
    return new Response(JSON.stringify({ items: [] }), {
      headers: { "Content-Type": "application/json" },
    });
  });
});

afterEach(() => {
  document.documentElement.classList.remove("dark");
  vi.unstubAllGlobals();
});

const ctx = (() => {
  const c = document.createElement("canvas");
  c.width = c.height = 1;
  return c.getContext("2d", { willReadFrequently: true })!;
})();

function paint(...layers: string[]) {
  ctx.clearRect(0, 0, 1, 1);
  for (const l of layers) {
    ctx.fillStyle = l;
    ctx.fillRect(0, 0, 1, 1);
  }
  return ctx.getImageData(0, 0, 1, 1).data.slice(0, 3);
}

function luminance(rgb: ArrayLike<number>) {
  const [r, g, b] = Array.from(rgb, (v) => {
    const c = v / 255;
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
  });
  return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!;
}

function contrasts(bar: HTMLElement) {
  const ground = getComputedStyle(bar).backgroundColor;
  return [...bar.querySelectorAll<HTMLElement>("button")].map((b) => {
    const s = getComputedStyle(b);
    const back = paint(ground, s.backgroundColor);
    const text = paint(ground, s.backgroundColor, s.color);
    const [hi, lo] = [luminance(back), luminance(text)].sort((x, y) => y - x);
    return {
      name: b.getAttribute("aria-label") ?? b.textContent,
      ratio: Math.round(((hi! + 0.05) / (lo! + 0.05)) * 10) / 10,
      height: b.getBoundingClientRect().height,
    };
  });
}

describe("ContainersPage selection bar", () => {
  it("keeps every action readable on the inverted bar in light and dark", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<ContainersPage />, { path: "/containers" });
    const boxes = () => [...document.querySelectorAll<HTMLElement>("tbody [role=checkbox]")];
    await expect.poll(() => boxes().length).toBe(2);
    const bar = () =>
      screen.container.querySelector<HTMLElement>("button[aria-label=Close]")?.parentElement ??
      null;
    expect(bar()).toBeNull();
    const check = async () => {
      await expect
        .poll(() => contrasts(bar()!).map((c) => [c.name, c.ratio >= 4.5, c.height]))
        .toEqual(["Start", "Restart", "Stop", "Delete", "Close"].map((n) => [n, true, 32]));
    };
    await act(() => boxes()[0]!.click());
    await expect.poll(() => bar()).not.toBeNull();
    await check();
    await act(() => boxes()[1]!.click());
    await check();
    document.documentElement.classList.add("dark");
    await check();
    await act(() => bar()!.querySelector<HTMLElement>("[aria-label=Close]")!.click());
    await expect.poll(() => bar()).toBeNull();
  });
});

describe("ContainersPage bulk actions", () => {
  afterEach(() => setCurrentNode(LOCAL_NODE));

  it("keeps every request of a batch on the node it started on", async () => {
    const sent: string[] = [];
    let gone = 0;
    vi.stubGlobal("fetch", async (input: Request) => {
      const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
      const json = (body: unknown) =>
        new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
      if (input.method === "DELETE" || input.method === "POST") {
        sent.push(`${input.method} ${path} ${input.headers.get(NODE_HEADER)}`);
        if (++gone === 1) setCurrentNode(LOCAL_NODE);
        await new Promise((r) => setTimeout(r, 20));
        return new Response(null, { status: 204 });
      }
      if (path === "/containers")
        return json({ items: [container("app-1"), container("app-2"), container("app-3")] });
      if (path.startsWith("/egress") || path.startsWith("/outbound"))
        return json({ dns: { enabled: false }, connections: { enabled: false } });
      return json({ items: [] });
    });
    setCurrentNode("n1");
    await page.viewport(1440, 900);
    await using screen = await render(<ContainersPage />, { path: "/containers" });
    const boxes = () => [...document.querySelectorAll<HTMLElement>("tbody [role=checkbox]")];
    await expect.poll(() => boxes().length).toBe(3);
    for (const b of boxes()) await act(() => b.click());
    const bar = () =>
      screen.container.querySelector<HTMLElement>("button[aria-label=Close]")!.parentElement!;
    const button = (name: string) =>
      [...bar().querySelectorAll<HTMLElement>("button")].find((b) => b.textContent === name)!;

    await act(() => button("Stop").click());
    await expect.poll(() => sent.length).toBe(3);
    expect(sent.every((s) => s.startsWith("POST ") && s.endsWith(" n1"))).toBe(true);

    sent.length = 0;
    gone = 0;
    setCurrentNode("n1");
    await expect.poll(() => boxes().filter((b) => b.dataset.checked !== undefined).length).toBe(0);
    for (const b of boxes()) await act(() => b.click());
    await act(() => button("Delete").click());
    setCurrentNode(LOCAL_NODE);
    await screen.getByRole("alertdialog").getByRole("button", { name: "Delete" }).click();
    await expect.poll(() => sent.length).toBe(3);
    expect(sent).toEqual(["app-1", "app-2", "app-3"].map((n) => `DELETE /containers/id-${n} n1`));
  });
});
