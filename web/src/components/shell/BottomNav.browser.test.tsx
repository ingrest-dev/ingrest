import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import StickyApplyBar from "@/components/StickyApplyBar";
import { SidebarProvider } from "@/components/ui/sidebar";
import { Toaster } from "@/components/ui/toast";
import { notifySuccess } from "@/composables/feedback";
import { render } from "../../../test/render";
import BottomNav from "./BottomNav";

let firing = 3;
beforeEach(() => {
  firing = 3;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    const body = path.endsWith("/alerts")
      ? { firing: Array.from({ length: firing }, (_, i) => ({ id: `a${i}` })), recent: [] }
      : path.endsWith("/nodes")
        ? { items: [] }
        : { id: "local", name: "web1", host: { hostname: "web1" }, items: [] };
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
});
afterEach(async () => {
  vi.unstubAllGlobals();
  await page.viewport(1440, 900);
});

const nav = () => document.querySelector<HTMLElement>('[data-slot="bottom-nav"]')!;
const current = () =>
  [...nav().querySelectorAll('[aria-current="page"]')].map((el) => el.textContent?.trim());

function tabs() {
  return [...nav().querySelectorAll<HTMLElement>("li > *")].map((el) => {
    const label = el.querySelector("span:last-child")!;
    const lh = parseFloat(getComputedStyle(label).lineHeight);
    const r = el.getBoundingClientRect();
    return {
      text: label.textContent,
      oneLine: label.getBoundingClientRect().height < lh * 1.5,
      height: Math.round(r.height),
    };
  });
}

it("is a five-tab bar on a phone: one line each, the current one marked, alerts counted", async () => {
  await page.viewport(400, 800);
  await using screen = await render(
    <SidebarProvider>
      <BottomNav />
    </SidebarProvider>,
    { path: "/sites" },
  );
  await expect.element(screen.getByRole("navigation", { name: "Sections" })).toBeVisible();
  expect(tabs()).toEqual(
    ["Dashboard", "Sites", "Deploy", "Alerts", "More"].map((text) => ({
      text,
      oneLine: true,
      height: 56,
    })),
  );
  const box = nav().getBoundingClientRect();
  expect([Math.round(box.bottom), Math.round(box.width)]).toEqual([800, 400]);
  expect(current()).toEqual(["Sites"]);
  await expect.element(screen.getByText("3", { exact: true })).toBeVisible();
  const badge = screen.getByText("3", { exact: true }).element();
  const link = badge.closest("a")!;
  const icon = link.querySelector("svg")!.getBoundingClientRect();
  const label = link.lastElementChild!.getBoundingClientRect();
  const b = badge.getBoundingClientRect();
  const style = getComputedStyle(badge);
  expect({
    height: Math.round(b.height),
    solid: !style.backgroundColor.includes("/"),
    text: style.color,
    radius: parseFloat(style.borderRadius) >= b.height / 2,
    rightOfIconCenter: b.left > icon.left + icon.width / 2,
    aboveLabel: b.bottom <= label.top,
    overIconTop: b.top < icon.top,
  }).toEqual({
    height: 18,
    solid: true,
    text: "oklch(0.985 0 0)",
    radius: true,
    rightOfIconCenter: true,
    aboveLabel: true,
    overIconTop: true,
  });
  expect(getComputedStyle(document.body).getPropertyValue("--bottom-nav")).not.toBe("");

  await screen.getByRole("link", { name: /Deploy/ }).click();
  await vi.waitFor(() => expect(current()).toEqual(["Deploy"]));
});

it("opens every section from More and closes after a pick", async () => {
  await page.viewport(400, 800);
  await using screen = await render(
    <SidebarProvider>
      <BottomNav />
    </SidebarProvider>,
    { path: "/" },
  );
  for (const name of ["Firewall", "Settings"]) {
    await screen.getByRole("button", { name: "More" }).click();
    const sheet = page.getByRole("dialog");
    await expect.element(sheet.getByRole("heading", { name: "Sections" })).toBeVisible();
    expect(
      document.querySelector<HTMLElement>('[data-slot="sheet-content"]')!.dataset.swipeDirection,
    ).toBe("down");
    await sheet.getByRole("link", { name, exact: true }).click();
    await expect.poll(() => document.querySelector("[role=dialog]"), { timeout: 4000 }).toBeNull();
    expect(current()).toEqual([]);
    const more = screen.getByRole("button", { name: "More" }).element();
    expect(getComputedStyle(more).fontWeight).toBe("500");
  }
});

it("is hidden on a desktop and leaves no offset", async () => {
  await page.viewport(1440, 900);
  await using _screen = await render(
    <SidebarProvider>
      <BottomNav />
    </SidebarProvider>,
  );
  await vi.waitFor(() => expect(nav()).toBeTruthy());
  expect(getComputedStyle(nav()).display).toBe("none");
  expect(getComputedStyle(document.body).getPropertyValue("--bottom-nav")).toBe("");
});

it("keeps the apply bar and toasts above the bar on a phone", async () => {
  for (const [w, h] of [
    [400, 800],
    [1440, 900],
  ] as const) {
    await page.viewport(w, h);
    await using screen = await render(
      <SidebarProvider>
        <div className="flex flex-col p-4">
          <div className="h-[2000px]" />
          <StickyApplyBar text="2 changes" onApply={() => {}} onDiscard={() => {}} />
        </div>
        <BottomNav />
        <Toaster />
      </SidebarProvider>,
      { path: "/sites" },
    );
    notifySuccess("Saved");
    await expect.element(screen.getByText("Saved")).toBeVisible();
    const limit = w < 640 ? nav().getBoundingClientRect().top : h;
    const bar = screen.getByText("2 changes").element().closest(".bg-primary")!;
    const toast = document.querySelector('[data-slot="toast"]')!;
    await vi.waitFor(() => {
      expect(bar.getBoundingClientRect().bottom).toBeLessThanOrEqual(limit - 8);
      expect(toast.getBoundingClientRect().bottom).toBeLessThanOrEqual(limit - 8);
    });
  }
});
