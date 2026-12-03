import { useQuery } from "@tanstack/react-query";
import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { getHostTuning } from "@/api/gen";
import { requestSudo, sudoOpen, withSudo } from "@/composables/sudo";
import { i18n } from "@/i18n";
import { retryQuery } from "@/queryClient";
import { session, updateSession } from "@/session";
import SudoDialog from "./SudoDialog";

const calls: { url: string; body: unknown }[] = [];

afterEach(() => {
  vi.unstubAllGlobals();
  calls.length = 0;
  updateSession({
    totpEnabled: false,
    passkeysEnabled: false,
    passkeyRequired: false,
    sudoUntil: 0,
  });
});

function Probe() {
  const q = useQuery({
    queryKey: ["probe"],
    queryFn: async () => (await withSudo(() => getHostTuning())).data,
    retry: retryQuery,
    retryDelay: 20,
  });
  return <output data-testid="probe">{q.status}</output>;
}

const dialog = () => document.querySelector<HTMLElement>("[role=dialog]");
const settle = () => new Promise((r) => setTimeout(r, 300));

describe("SudoDialog", () => {
  it("asks for the password while TOTP is off and for a code while it is on", async () => {
    vi.stubGlobal("fetch", async (input: Request) => {
      calls.push({ url: input.url, body: await input.clone().json() });
      return new Response(JSON.stringify({ sudo_until: "2030-01-01T00:00:00Z" }), {
        headers: { "Content-Type": "application/json" },
      });
    });
    await page.viewport(1440, 900);
    await using _screen = await render(<SudoDialog />);
    for (const totp of [false, true, false]) {
      updateSession({ totpEnabled: totp, sudoUntil: 0 });
      const done = requestSudo();
      const dialog = await vi.waitFor(() => {
        const el = document.querySelector<HTMLElement>("[role=dialog]");
        expect(el).not.toBeNull();
        return el!;
      });
      const submit = dialog.querySelector<HTMLButtonElement>("button[type=submit]")!;
      await vi.waitFor(() => expect(submit.getBoundingClientRect().height).toBe(32));
      expect(submit.getBoundingClientRect().width).toBeLessThan(
        dialog.getBoundingClientRect().width / 2,
      );
      expect(submit.closest("[data-slot=dialog-footer]")).not.toBeNull();
      const password = dialog.querySelector<HTMLInputElement>("input[type=password]");
      expect(!!password, `totp ${totp}`).toBe(!totp);
      if (totp) {
        dialog.querySelector<HTMLButtonElement>("[data-slot=dialog-close]")?.click();
        await expect(done).rejects.toThrow("sudo canceled");
        continue;
      }
      password!.focus();
      document.execCommand("insertText", false, "a very long password");
      dialog.querySelector<HTMLButtonElement>("button[type=submit]")!.click();
      await done;
      expect(calls.at(-1)).toEqual({
        url: expect.stringContaining("/account/sudo/password"),
        body: { password: "a very long password" },
      });
      expect(session().sudoUntil).toBe(Date.parse("2030-01-01T00:00:00Z"));
    }
    expect(calls).toHaveLength(2);
  });

  it("follows passkey, TOTP and origin changes without ever asking for the password with a passkey", async () => {
    vi.stubGlobal("fetch", async (input: Request) => {
      calls.push({ url: input.url, body: await input.clone().json() });
      return new Response(JSON.stringify({ sudo_until: "2030-01-01T00:00:00Z" }), {
        headers: { "Content-Type": "application/json" },
      });
    });
    await page.viewport(1440, 900);
    await using _screen = await render(<SudoDialog />);
    const steps = [
      { name: "no passkey", totp: false, here: true, req: false, want: "password" },
      { name: "passkey added", totp: false, here: true, req: true, want: "passkey" },
      { name: "totp on too", totp: true, here: true, req: true, want: "passkey+code" },
      { name: "opened by IP with totp", totp: true, here: false, req: true, want: "code" },
      { name: "opened by IP without totp", totp: false, here: false, req: true, want: "elsewhere" },
      { name: "domain without passkeys", totp: false, here: true, req: false, want: "password" },
    ];
    for (const step of steps) {
      updateSession({
        totpEnabled: step.totp,
        passkeysEnabled: step.here,
        passkeyRequired: step.req,
        passkeyDomain: "panel.example.com",
        sudoUntil: 0,
      });
      const done = requestSudo().catch(() => {});
      const box = await vi.waitFor(() => {
        const el = dialog();
        expect(el).not.toBeNull();
        return el!;
      });
      const password = !!box.querySelector("input[type=password]");
      const code = !!box.querySelector("[data-input-otp], input[autocomplete=one-time-code]");
      const submit = box.querySelector<HTMLButtonElement>("button[type=submit]");
      const passkey = submit?.textContent === "Use a passkey";
      expect(password, step.name).toBe(step.want === "password");
      expect(passkey, step.name).toBe(step.want.startsWith("passkey"));
      expect(code, step.name).toBe(step.want.endsWith("code"));
      expect(!!submit, step.name).toBe(step.want !== "elsewhere");
      if (step.want === "elsewhere") expect(box.textContent).toContain("panel.example.com");
      box.querySelector<HTMLElement>("[data-slot=dialog-close]")!.click();
      await done;
      await vi.waitFor(() => expect(dialog()).toBeNull());
    }
    expect(calls).toHaveLength(0);
  });

  it("switches to the passkey when the server refuses the password of a stale session", async () => {
    vi.stubGlobal("fetch", async (input: Request) => {
      calls.push({ url: input.url, body: null });
      const json = (body: unknown, status = 200) =>
        new Response(JSON.stringify(body), {
          status,
          headers: { "Content-Type": "application/json" },
        });
      if (input.url.includes("/account/sudo/password"))
        return json(
          { status: 409, code: "passkey_required", detail: "a passkey is registered" },
          409,
        );
      return json({
        setup_required: false,
        authenticated: true,
        passkeys_enabled: true,
        passkey_domain: location.hostname,
        passkey_origins: [location.origin],
        passkey_required: true,
      });
    });
    await page.viewport(1440, 900);
    await using _screen = await render(<SudoDialog />);
    updateSession({
      totpEnabled: false,
      passkeysEnabled: true,
      passkeyRequired: false,
      sudoUntil: 0,
    });
    const done = requestSudo().catch(() => {});
    const box = await vi.waitFor(() => {
      const el = dialog();
      expect(el).not.toBeNull();
      return el!;
    });
    await userEvent.fill(
      box.querySelector<HTMLInputElement>("input[type=password]")!,
      "a very long password",
    );
    await userEvent.click(box.querySelector<HTMLElement>("button[type=submit]")!);
    await vi.waitFor(() => {
      expect(box.querySelector("input[type=password]")).toBeNull();
      expect(box.querySelector("button[type=submit]")?.textContent).toBe("Use a passkey");
    });
    expect(session().passkeyRequired).toBe(true);
    box.querySelector<HTMLElement>("[data-slot=dialog-close]")!.click();
    await done;
  });

  it("names the configured sudo lifetime in every mode and language", async () => {
    await page.viewport(1440, 900);
    await using _screen = await render(<SudoDialog />);
    const cases = [
      { timeout: 14400, en: "lasts 4 hours", ru: "действует 4 часа" },
      { timeout: 600, en: "lasts 10 minutes", ru: "действует 10 минут" },
    ];
    for (const c of cases)
      for (const lang of ["en", "ru"] as const)
        for (const mode of [
          { totpEnabled: false, passkeysEnabled: false, passkeyRequired: false },
          { totpEnabled: true, passkeysEnabled: false, passkeyRequired: false },
          { totpEnabled: false, passkeysEnabled: true, passkeyRequired: true },
          { totpEnabled: true, passkeysEnabled: true, passkeyRequired: true },
        ]) {
          await i18n.changeLanguage(lang);
          updateSession({ ...mode, sudoTimeout: c.timeout, sudoUntil: 0 });
          const done = requestSudo().catch(() => {});
          const box = await vi.waitFor(() => {
            const el = dialog();
            expect(el).not.toBeNull();
            return el!;
          });
          const text = box.querySelector("[data-slot=dialog-description]")?.textContent ?? "";
          expect(text, `${lang} ${JSON.stringify(mode)}`).toContain(c[lang]);
          expect(text).not.toContain("15");
          box.querySelector<HTMLElement>("[data-slot=dialog-close]")!.click();
          await done;
          await vi.waitFor(() => expect(dialog()).toBeNull());
        }
    await i18n.changeLanguage("en");
  });

  it("stays closed after cancel, close or Escape and runs the action once after confirm", async () => {
    let inSudo = false;
    let actions = 0;
    vi.stubGlobal("fetch", async (input: Request) => {
      const json = (body: unknown, status = 200) =>
        new Response(JSON.stringify(body), {
          status,
          headers: { "Content-Type": "application/json" },
        });
      if (input.url.includes("/account/sudo/password")) {
        inSudo = true;
        return json({ sudo_until: "2030-01-01T00:00:00Z" });
      }
      actions++;
      if (!inSudo) return json({ status: 403, code: "sudo_required", detail: "confirm" }, 403);
      return json({ items: [] });
    });
    await page.viewport(1440, 900);
    await using screen = await render(
      <>
        <SudoDialog />
        <Probe />
      </>,
    );
    const state = () => screen.container.querySelector("[data-testid=probe]")!.textContent;
    const reopen = async (expected: number) => {
      void screen.client.refetchQueries({ queryKey: ["probe"] });
      await vi.waitFor(() => expect(dialog()).not.toBeNull());
      expect(actions).toBe(expected);
    };
    const closed = async (how: string, expected: number) => {
      await vi.waitFor(() => expect(dialog(), how).toBeNull());
      await settle();
      expect(dialog(), how).toBeNull();
      expect(sudoOpen.get(), how).toBe(false);
      expect(actions, how).toBe(expected);
      expect(state(), how).toBe("error");
    };

    await vi.waitFor(() => expect(dialog()).not.toBeNull());
    expect(actions).toBe(1);
    const cancel = [...dialog()!.querySelectorAll("button")].find(
      (b) => b.textContent === "Cancel",
    )!;
    await userEvent.click(cancel);
    await closed("cancel", 1);

    await reopen(2);
    await userEvent.click(dialog()!.querySelector<HTMLElement>("[data-slot=dialog-close]")!);
    await closed("close", 2);

    await reopen(3);
    await userEvent.keyboard("{Escape}");
    await closed("escape", 3);

    await reopen(4);
    const password = dialog()!.querySelector<HTMLInputElement>("input[type=password]")!;
    await userEvent.fill(password, "a very long password");
    await userEvent.click(dialog()!.querySelector<HTMLElement>("button[type=submit]")!);
    await vi.waitFor(() => expect(state()).toBe("success"));
    await vi.waitFor(() => expect(dialog()).toBeNull());
    expect(actions).toBe(5);
  });

  it("keeps the passkey button inside the dialog", async () => {
    await page.viewport(1440, 900);
    updateSession({
      passkeysEnabled: true,
      passkeyRequired: true,
      totpEnabled: false,
      sudoUntil: 0,
    });
    await using _screen = await render(<SudoDialog />);
    for (const lang of ["en", "ru"]) {
      await i18n.changeLanguage(lang);
      const done = requestSudo().catch(() => {});
      const box = await vi.waitFor(() => {
        const el = dialog();
        expect(el).not.toBeNull();
        return el!;
      });
      const footer = box.querySelector<HTMLElement>("[data-slot=dialog-footer]")!;
      await vi.waitFor(() => expect(footer.getBoundingClientRect().width).toBeGreaterThan(0));
      const outer = box.getBoundingClientRect();
      const rows = new Set(
        [...footer.querySelectorAll("button")].map((b) => b.getBoundingClientRect().top),
      );
      expect(rows.size, lang).toBe(1);
      for (const b of box.querySelectorAll("button")) {
        const r = b.getBoundingClientRect();
        expect(r.left, `${lang} ${b.textContent}`).toBeGreaterThanOrEqual(outer.left);
        expect(r.right, `${lang} ${b.textContent}`).toBeLessThanOrEqual(outer.right);
      }
      box.querySelector<HTMLElement>("[data-slot=dialog-close]")!.click();
      await done;
      await vi.waitFor(() => expect(dialog()).toBeNull());
    }
    await i18n.changeLanguage("en");
  });
});
