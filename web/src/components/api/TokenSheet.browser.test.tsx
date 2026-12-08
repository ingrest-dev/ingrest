import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent, type Locator } from "vite-plus/test/browser";
import { useEffect, useState } from "react";
import { i18n, loadLocale, type Locale } from "@/i18n";
import en from "@/locales/en";
import { render } from "../../../test/render";
import TokenSheet from "./TokenSheet";

const keys = Object.keys(en.apiPage.areas);
const readOnly = new Set(["events", "metrics", "dns", "report"]);
const scopes = keys.flatMap((k) => (readOnly.has(k) ? [`${k}:read`] : [`${k}:read`, `${k}:write`]));
let sent: { scopes: string[]; sources?: string[]; blocked_sources?: string[] }[] = [];

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

async function press(locator: Locator) {
  await expect.element(locator).toBeInTheDocument();
  (locator.element() as HTMLElement).click();
}

function Opened() {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const id = setTimeout(() => setOpen(true));
    return () => clearTimeout(id);
  }, []);
  return <TokenSheet open={open} onOpenChange={setOpen} token={null} scopes={scopes} />;
}

function rows() {
  return [...document.querySelectorAll<HTMLElement>("[data-slot=sheet-body] form .border-b")];
}

beforeEach(() => {
  sent = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    if (input.method === "POST") {
      sent.push(await input.json());
      return respond({ token: "igt_test", item: {} });
    }
    if (input.url.endsWith("/geoip"))
      return respond({ databases: [{ name: "asn", present: true }] });
    return respond({ items: [] });
  });
});
afterEach(async () => {
  vi.unstubAllGlobals();
  await i18n.changeLanguage("en");
});

describe("token sheet", () => {
  for (const lang of ["en", "ru"] as Locale[]) {
    it(`lists every area with its own icon, sorted by the ${lang} label`, async () => {
      await page.viewport(400, 860);
      await loadLocale(lang);
      await i18n.changeLanguage(lang);
      await using screen = await render(<Opened />);
      await expect.element(screen.getByRole("dialog")).toBeVisible();
      const body = document.querySelector<HTMLElement>("[data-slot=sheet-body]");
      expect(body && getComputedStyle(body).overflowY).toBe("auto");
      const list = rows();
      expect(list).toHaveLength(keys.length);
      const labels = list.map((r) => r.querySelector("span")?.textContent ?? "");
      expect(labels).toEqual([...labels].sort((a, b) => a.localeCompare(b, lang)));
      const iconless = list
        .filter((r) => !r.querySelector("svg[data-area-icon]"))
        .map((r) => r.textContent);
      expect(iconless).toEqual([]);
      const clipped = list
        .filter((r) => {
          const control = r.querySelector<HTMLElement>("[data-slot=area-level]")!;
          const row = r.getBoundingClientRect();
          const box = control.getBoundingClientRect();
          return (
            box.left < row.left ||
            box.right > row.right + 0.5 ||
            control.scrollWidth > control.clientWidth + 0.5 ||
            [...control.querySelectorAll<HTMLElement>("button, [role=tab]")].some(
              (b) => b.scrollWidth > b.clientWidth + 0.5,
            )
          );
        })
        .map((r) => r.textContent);
      expect(clipped).toEqual([]);
    });
  }

  it("sends the scopes it shows after each edit", async () => {
    await using screen = await render(<Opened />);
    await expect.element(screen.getByRole("dialog")).toBeVisible();
    await screen.getByLabelText("Name").fill("ci");
    const shown = () =>
      document.querySelector("[data-slot=sheet-body] form .font-mono")?.textContent ?? "";
    await expect.poll(shown).toBe("*:read");
    await press(screen.getByRole("button", { name: "Full access" }));
    await expect.poll(shown).toBe("*:write");
    await press(screen.getByRole("tab", { name: "None" }).first());
    await expect.poll(() => shown().split(" ").length).toBe(keys.length - 1);
    expect(shown()).not.toContain("*");
    await press(screen.getByRole("button", { name: "Read only" }));
    await expect.poll(shown).toBe("*:read");
    const final = shown();
    await press(screen.getByRole("button", { name: "Create token" }));
    await expect.poll(() => sent.length).toBe(1);
    expect(sent[0].scopes.join(" ")).toBe(final);
  });
  it("keeps allowed and blocked sources apart through edits", async () => {
    await using screen = await render(<Opened />);
    await expect.element(screen.getByRole("dialog")).toBeVisible();
    await screen.getByLabelText("Name").fill("ci");
    const allowed = screen.getByRole("combobox", { name: en.apiPage.sources.allowed });
    const blocked = screen.getByRole("combobox", { name: en.apiPage.sources.blocked });
    const tags = () =>
      [...document.querySelectorAll("[data-slot=tags-input-item]")].map((el) => el.textContent);
    await allowed.fill("10.0.0.0/8");
    await userEvent.keyboard("{Enter}");
    await allowed.fill("as64500");
    await userEvent.keyboard("{Enter}");
    await blocked.fill("10.0.0.7");
    await userEvent.keyboard("{Enter}");
    await expect.poll(tags).toEqual(["10.0.0.0/8", "@asn:64500", "10.0.0.7"]);
    await press(screen.getByRole("button", { name: "Create token" }));
    await expect.poll(() => sent.length).toBe(1);
    expect(sent[0].sources).toEqual(["10.0.0.0/8", "@asn:64500"]);
    expect(sent[0].blocked_sources).toEqual(["10.0.0.7"]);
    expect(sent[0]).not.toHaveProperty("allowed_cidrs");
  });
});
