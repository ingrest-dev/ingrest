import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import { onPasskeyOrigin } from "@/session";
import SettingsSecurity from "./SettingsSecurity";

type State = {
  totp: boolean;
  domain: string;
  enabled: boolean;
  origins?: string[];
  passkeys?: number;
};

function serve(st: State) {
  vi.stubGlobal("fetch", async (input: Request | string) => {
    const url = typeof input === "string" ? input : input.url;
    let body: unknown = { items: [] };
    if (url.endsWith("/account"))
      body = {
        username: "admin",
        totp_enabled: st.totp,
        passkeys: st.passkeys ?? 0,
        recovery_codes_left: st.totp ? 10 : 0,
        passkeys_enabled: st.enabled,
        passkey_domain: st.domain || undefined,
        passkey_origins: st.origins,
        idle_timeout: 1800,
        absolute_timeout: 43200,
        sudo_timeout: 900,
        timeout_defaults: { idle_timeout: 1800, absolute_timeout: 43200, sudo_timeout: 900 },
      };
    if (url.endsWith("/panel/access"))
      body = {
        urls: [`https://${st.domain}:4443/entryPath1`, "https://192.0.2.1:4443/entryPath1"],
      };
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
});

const buttons = (root: HTMLElement) =>
  [...root.querySelectorAll<HTMLButtonElement>("[data-slot=button]")].map((b) => ({
    text: b.textContent?.trim() ?? "",
    disabled: b.disabled,
  }));

describe("SettingsSecurity", () => {
  it("passkeys work only at an exact origin", () => {
    const origins = ["https://panel.example.com:4443", "https://panel.example.com"];
    expect(onPasskeyOrigin(origins, "https://panel.example.com:4443")).toBe(true);
    expect(onPasskeyOrigin(origins, "https://panel.example.com")).toBe(true);
    expect(onPasskeyOrigin(origins, "https://sub.panel.example.com")).toBe(false);
    expect(onPasskeyOrigin(["https://example.com"], "https://panel.example.com")).toBe(false);
    expect(onPasskeyOrigin(origins, "https://panel.example.com:9999")).toBe(false);
    expect(onPasskeyOrigin(origins, "https://192.0.2.1:4443")).toBe(false);
    expect(onPasskeyOrigin(undefined, "https://localhost")).toBe(false);
    expect(onPasskeyOrigin(["https://Panel.example.com:443/"], "https://panel.example.com")).toBe(
      true,
    );
    expect(onPasskeyOrigin(["not a url"], "https://panel.example.com")).toBe(false);
  });

  it("follows TOTP and passkey state through a toggle sequence", async () => {
    const steps: (State & { name: string })[] = [
      { name: "fresh install at an IP", totp: false, domain: "", enabled: false },
      {
        name: "passkeys left without a domain",
        totp: false,
        domain: "",
        enabled: false,
        passkeys: 1,
      },
      {
        name: "passkeys left without a domain, TOTP on",
        totp: true,
        domain: "",
        enabled: false,
        passkeys: 1,
      },
      {
        name: "TOTP on, domain set, opened at the IP",
        totp: true,
        domain: "panel.example.com",
        enabled: true,
        origins: ["https://panel.example.com:4443"],
      },
      {
        name: "opened at the domain",
        totp: true,
        domain: location.hostname,
        enabled: true,
        origins: [location.origin],
      },
      {
        name: "same host, another port",
        totp: true,
        domain: location.hostname,
        enabled: true,
        origins: [`https://${location.hostname}:4443`],
      },
      {
        name: "TOTP off again",
        totp: false,
        domain: location.hostname,
        enabled: true,
        origins: [location.origin],
      },
    ];
    for (const step of steps) {
      serve(step);
      await using screen = await render(<SettingsSecurity />);
      const root = screen.container as HTMLElement;
      const here = step.enabled && !!step.origins?.includes(location.origin);
      await vi.waitFor(() => {
        const list = buttons(root);
        expect(
          list.some((b) => b.text === (step.totp ? "Reconfigure" : "Turn on")),
          step.name,
        ).toBe(true);
        expect(
          list.some((b) => b.text === "Turn off"),
          step.name,
        ).toBe(step.totp);
        expect(root.textContent?.includes("Recovery codes"), step.name).toBe(step.totp);
        expect(list.find((b) => b.text === "Add")!.disabled, step.name).toBe(!here);
        expect(!!root.querySelector('a[href$="/settings#panel"]'), step.name).toBe(!step.enabled);
        expect(root.textContent?.includes("the password alone no longer signs in"), step.name).toBe(
          here,
        );
        expect(root.textContent?.includes("the password alone signs in again"), step.name).toBe(
          !step.enabled && !step.totp && (step.passkeys ?? 0) > 0,
        );
      });
      const rows = [...root.querySelectorAll<HTMLElement>("[data-slot=setting-row]")];
      expect(rows.length, step.name).toBeGreaterThanOrEqual(2);
      for (const row of rows) {
        const label = row.querySelector<HTMLElement>("span")!;
        expect(getComputedStyle(label).fontSize, step.name).toBe("14px");
        expect(getComputedStyle(row.querySelector(".text-muted-foreground")!).fontSize).toBe(
          "14px",
        );
        for (const b of row.querySelectorAll<HTMLElement>("[data-slot=button]"))
          expect(b.getBoundingClientRect().height, `${step.name}: ${b.textContent}`).toBe(32);
      }
      if (step.enabled && !here) {
        await vi.waitFor(() =>
          expect(
            root.querySelector<HTMLAnchorElement>(`a[href^="https://${step.domain}"]`)?.href,
          ).toBe(`https://${step.domain}:4443/entryPath1`),
        );
      }
    }
  });
});

describe("passkeys card while the list loads", () => {
  it("keeps its height from the first frame to the loaded list", async () => {
    for (const count of [0, 1, 2]) {
      let release!: () => void;
      const held = new Promise<void>((r) => (release = r));
      vi.stubGlobal("fetch", async (input: Request) => {
        const url = new URL(input.url);
        let body: unknown = { items: [] };
        if (url.pathname.endsWith("/account"))
          body = {
            username: "admin",
            totp_enabled: false,
            passkeys: count,
            recovery_codes_left: 0,
            passkeys_enabled: false,
            idle_timeout: 1800,
            absolute_timeout: 43200,
            sudo_timeout: 900,
            timeout_defaults: { idle_timeout: 1800, absolute_timeout: 43200, sudo_timeout: 900 },
          };
        if (url.pathname.endsWith("/account/passkeys")) {
          await held;
          body = {
            items: Array.from({ length: count }, (_, i) => ({
              id: `pk${i}`,
              name: `key ${i}`,
              created_at: "2026-11-01T00:00:00Z",
            })),
          };
        }
        return new Response(JSON.stringify(body), {
          headers: { "Content-Type": "application/json" },
        });
      });
      await using screen = await render(<SettingsSecurity />);
      const card = () =>
        [
          ...(screen.container as HTMLElement).querySelectorAll<HTMLElement>("[data-slot=card]"),
        ][0]!;
      await vi.waitFor(() => {
        expect(screen.container.textContent).toContain("Passkeys");
        expect(screen.container.querySelector(".invisible")).toBeNull();
      });
      const before = card().getBoundingClientRect().height;
      release();
      await vi.waitFor(() => {
        expect(card().querySelector("[data-slot=passkeys-loading]")).toBeNull();
        if (count) expect(card().textContent).toContain("key 0");
      });
      expect({ count, height: card().getBoundingClientRect().height }).toEqual({
        count,
        height: before,
      });
    }
  });
});

describe("password change", () => {
  it("asks for sudo, retries once, and stays open when sudo is canceled", async () => {
    let inSudo = false;
    const posts: { sudo: boolean; body: unknown }[] = [];
    vi.stubGlobal("fetch", async (input: Request) => {
      const url = new URL(input.url);
      const json = (body: unknown, status = 200) =>
        new Response(JSON.stringify(body), {
          status,
          headers: { "Content-Type": "application/json" },
        });
      if (url.pathname.endsWith("/account/password")) {
        posts.push({ sudo: inSudo, body: await input.json() });
        if (!inSudo) return json({ status: 403, code: "sudo_required", detail: "confirm" }, 403);
        return new Response(null, { status: 204 });
      }
      if (url.pathname.endsWith("/account"))
        return json({
          username: "admin",
          totp_enabled: true,
          passkeys: 0,
          recovery_codes_left: 10,
          passkeys_enabled: false,
          idle_timeout: 1800,
          absolute_timeout: 43200,
          sudo_timeout: 900,
          timeout_defaults: { idle_timeout: 1800, absolute_timeout: 43200, sudo_timeout: 900 },
        });
      return json({ items: [] });
    });
    await using screen = await render(<SettingsSecurity />);
    const root = screen.container as HTMLElement;
    const open = async () => {
      await vi.waitFor(() => expect(root.textContent).toContain("Password"));
      const row = [...root.querySelectorAll<HTMLElement>("[data-slot=setting-row]")].find((r) =>
        r.textContent?.startsWith("Password"),
      )!;
      await userEvent.click(row.querySelector<HTMLElement>("[data-slot=button]")!);
      const current = await vi.waitFor(() => {
        const el = document.querySelector<HTMLInputElement>("#pw-current");
        expect(el).not.toBeNull();
        return el!;
      });
      await userEvent.fill(current, "old password here");
      await userEvent.fill(
        document.querySelector<HTMLInputElement>("#pw-new")!,
        "a brand new password",
      );
      await userEvent.click(
        document.querySelector<HTMLElement>('button[form="settings-password"]')!,
      );
      await vi.waitFor(() => expect(sudoOpen.get()).toBe(true));
    };

    await open();
    expect(posts).toHaveLength(1);
    sudoDone(false);
    await vi.waitFor(() => expect(sudoOpen.get()).toBe(false));
    expect(document.querySelector("#pw-current")).not.toBeNull();
    expect(document.querySelector("#settings-password [data-slot=field-error]")).toBeNull();
    expect(posts).toHaveLength(1);

    await userEvent.click(document.querySelector<HTMLElement>('button[form="settings-password"]')!);
    await vi.waitFor(() => expect(sudoOpen.get()).toBe(true));
    expect(posts).toHaveLength(2);
    inSudo = true;
    sudoDone(true);
    await vi.waitFor(() => expect(document.querySelector("#pw-current")).toBeNull());
    expect(posts.map((p) => p.sudo)).toEqual([false, false, true]);
    expect(posts[2]!.body).toEqual({
      current: "old password here",
      new: "a brand new password",
      revoke_api: false,
    });
  });
});
