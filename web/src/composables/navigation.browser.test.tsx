import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  Outlet,
  RouterProvider,
} from "@tanstack/react-router";
import { createRoot } from "react-dom/client";
import { afterEach, describe, expect, it } from "vite-plus/test";
import { useRoute, useRouter } from "@/lib/nav";
import { act } from "../../test/render";
import { DIM_DELAY, loading, settle, startNavigation, usePageTransition } from "./navigation";

function Shell() {
  const page = usePageTransition();
  return (
    <div data-testid="page" data-dim={page.dim} data-entry={page.entry} aria-busy={page.dim}>
      <Outlet key={page.path} />
    </div>
  );
}

function Page({ path }: { path: string }) {
  const route = useRoute();
  const router = useRouter();
  return (
    <>
      <h1>{path}</h1>
      <span data-testid="hash">{route.hash}</span>
      <span data-testid="query">{route.query.key ?? ""}</span>
      <button onClick={() => void router.replace({ hash: "#events" })}>tab</button>
      <button onClick={() => void router.patch({ key: undefined })}>drop key</button>
    </>
  );
}

let release: (() => void) | null = null;
let gate: Promise<void> | null = null;
let cleanup: (() => void) | null = null;

function setup(initial: string) {
  const root = createRootRoute({ component: Shell });
  const page = (path: string, slow: boolean) =>
    createRoute({
      getParentRoute: () => root,
      path,
      loader: slow ? () => gate ?? undefined : undefined,
      component: () => <Page path={path} />,
    });
  const router = createRouter({
    routeTree: root.addChildren([
      page("/a", false),
      page("/b", true),
      page("/c", false),
      page("/d", true),
    ]),
    history: createMemoryHistory({ initialEntries: [initial] }),
    defaultPendingMs: 10_000,
    defaultGcTime: 0,
  });
  const container = document.createElement("div");
  document.body.append(container);
  const view = createRoot(container);
  cleanup = () => {
    view.unmount();
    container.remove();
  };
  return { router, container, view };
}

const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));

function hold() {
  gate = new Promise<void>((resolve) => (release = resolve));
}

function state(container: HTMLElement) {
  const el = container.querySelector<HTMLElement>("[data-testid=page]")!;
  return {
    dim: el.dataset.dim === "true",
    entry: el.dataset.entry,
    title: el.querySelector("h1")?.textContent,
    hash: el.querySelector("[data-testid=hash]")?.textContent,
    query: el.querySelector("[data-testid=query]")?.textContent,
  };
}

afterEach(() => {
  release?.();
  cleanup?.();
  cleanup = null;
});

async function start(initial = "/a") {
  const s = setup(initial);
  await act(() => s.view.render(<RouterProvider router={s.router} />));
  await expect.poll(() => state(s.container).title).toBe(initial.replace(/[?#].*/, ""));
  return s;
}

describe("usePageTransition", () => {
  it("keeps the old page and dims it only while a slow load lasts", async () => {
    const { router, container } = await start();
    const steps: Array<[string, boolean]> = [
      ["/b", true],
      ["/c", false],
      ["/b", true],
      ["/a", false],
      ["/b", true],
    ];
    for (const [to, slow] of steps) {
      const from = state(container).title;
      hold();
      void router.navigate({ to });
      if (slow) {
        await wait(DIM_DELAY / 3);
        expect(state(container)).toMatchObject({ dim: false, title: from });
        await wait(DIM_DELAY * 2);
        expect(state(container)).toMatchObject({ dim: true, title: from });
        release?.();
      }
      await expect.poll(() => state(container).title).toBe(to);
      expect(state(container)).toMatchObject({ dim: false, entry: slow ? "dimmed" : "plain" });
    }
  });

  it("ignores a query patch from the page being left", async () => {
    const { router, container } = await start("/a?key=1");
    hold();
    void router.navigate({ href: "/b?key=2" });
    await wait(DIM_DELAY / 3);
    expect(state(container)).toMatchObject({ title: "/a", query: "1" });
    container.querySelector<HTMLButtonElement>("button:nth-of-type(2)")!.click();
    await wait(DIM_DELAY / 3);
    release?.();
    await expect.poll(() => state(container).title).toBe("/b");
    expect(state(container).query).toBe("2");
    container.querySelector<HTMLButtonElement>("button:nth-of-type(2)")!.click();
    await expect.poll(() => state(container).query).toBe("");
  });

  it("stays dimmed when the target changes during a load", async () => {
    const { router, container } = await start();
    hold();
    void router.navigate({ to: "/b" });
    await wait(DIM_DELAY * 2);
    expect(state(container).dim).toBe(true);
    void router.navigate({ to: "/d" });
    for (let i = 0; i < 6; i++) {
      await wait(DIM_DELAY / 4);
      expect(state(container)).toMatchObject({ dim: true, title: "/a" });
    }
    release?.();
    await expect.poll(() => state(container).title).toBe("/d");
  });

  it("gives the old page its own location while the next one loads", async () => {
    const { router, container } = await start("/a?key=x#rules");
    expect(state(container)).toMatchObject({ hash: "#rules", query: "x" });
    hold();
    void router.navigate({ to: "/b" });
    for (let i = 0; i < 4; i++) {
      await wait(DIM_DELAY / 2);
      expect(state(container)).toMatchObject({ title: "/a", hash: "#rules", query: "x" });
    }
    release?.();
    await expect.poll(() => state(container).title).toBe("/b");
    expect(state(container)).toMatchObject({ hash: "", query: "" });
  });

  it("follows in-page hash changes at once", async () => {
    const { container } = await start("/a#rules");
    container.querySelector("button")!.click();
    await expect.poll(() => state(container).hash).toBe("#events");
    expect(state(container)).toMatchObject({ title: "/a", dim: false });
  });
});

describe("route progress", () => {
  it("is not ended by the settle of an earlier navigation", async () => {
    startNavigation();
    settle();
    startNavigation();
    await wait(150);
    expect(loading.get()).toBe(true);
    settle();
    await expect.poll(() => loading.get()).toBe(false);
  });
});
