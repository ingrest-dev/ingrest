import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import { i18n, loadLocale } from "@/i18n";
import SettingsTimeouts from "./SettingsTimeouts";

const account = {
  absolute_timeout: 86400,
  idle_timeout: 7200,
  sudo_timeout: 600,
  timeout_defaults: { absolute_timeout: 604800, idle_timeout: 86400, sudo_timeout: 900 },
};

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request | string) => {
    const url = typeof input === "string" ? input : input.url;
    const body = url.includes("/sessions") ? { items: [] } : account;
    return new Response(JSON.stringify(body), {
      headers: { "Content-Type": "application/json" },
    });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  void i18n.changeLanguage("en");
});

describe("SettingsTimeouts", () => {
  it("lays out like the other settings cards and shows the reset as a button", async () => {
    await using screen = await render(<SettingsTimeouts />);
    await vi.waitFor(() =>
      expect(screen.container.querySelectorAll("[role=combobox]")).toHaveLength(3),
    );
    const hints = [...screen.container.querySelectorAll("label + span")];
    expect(hints).toHaveLength(3);
    for (const hint of hints) expect(getComputedStyle(hint).fontSize).toBe("14px");
    const reset = [...screen.container.querySelectorAll("[data-slot=button]")].find((b) =>
      b.textContent?.includes("default"),
    )!;
    expect(getComputedStyle(reset).borderTopColor).not.toBe("rgba(0, 0, 0, 0)");
    expect(reset.querySelector("svg")).not.toBeNull();
  });

  it.each(["en", "ru"] as const)(
    "shows the default mark only in the list, and the list fits it (%s)",
    async (lang) => {
      await loadLocale(lang);
      await i18n.changeLanguage(lang);
      const mark = i18n.t("settings.timeouts.default");
      await using screen = await render(<SettingsTimeouts />);
      await vi.waitFor(() =>
        expect(screen.container.querySelectorAll("[role=combobox]")).toHaveLength(3),
      );
      const idle = screen.container.querySelector<HTMLElement>("#st-idle_timeout")!;
      expect(idle.textContent).not.toContain(mark);
      idle.click();
      const list = await vi.waitFor(() => {
        const el = document.querySelector<HTMLElement>("[role=listbox]");
        expect(el).not.toBeNull();
        return el!;
      });
      const popup = list.closest<HTMLElement>("[data-slot=select-content]")!;
      expect(popup.offsetWidth).toBeGreaterThanOrEqual(idle.offsetWidth);
      const marked = [...list.querySelectorAll<HTMLElement>("[role=option]")].find((o) =>
        o.textContent?.includes(mark),
      )!;
      expect(marked).toBeDefined();
      const text = marked.firstElementChild as HTMLElement;
      expect(text.scrollWidth).toBeLessThanOrEqual(text.clientWidth);
      expect(text.offsetLeft + text.offsetWidth).toBeLessThanOrEqual(marked.offsetWidth - 24);
    },
  );
});
