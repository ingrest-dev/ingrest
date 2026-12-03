import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { updateSession } from "@/session";
import LoginPage from "./LoginPage";

const calls: string[] = [];

afterEach(() => {
  vi.unstubAllGlobals();
  calls.length = 0;
  updateSession({ passkeysEnabled: false, passkeyDomain: "" });
});

function stub(next: string) {
  vi.stubGlobal("fetch", async (input: Request) => {
    calls.push(new URL(input.url).pathname);
    return new Response(JSON.stringify({ challenge: next === "passkey" ? "" : "c1", next }), {
      headers: { "Content-Type": "application/json" },
    });
  });
}

async function signIn() {
  await userEvent.fill(page.getByLabelText("Username"), "admin");
  await userEvent.fill(page.getByLabelText("Password", { exact: true }), "a very long password");
  await userEvent.click(page.getByRole("button", { name: "Sign in", exact: true }));
}

describe("LoginPage", () => {
  it("asks for the passkey after the password and never finishes with the password alone", async () => {
    await page.viewport(1440, 900);
    for (const here of [true, false]) {
      updateSession({ passkeysEnabled: here, passkeyDomain: "panel.example.com" });
      stub("passkey");
      await using screen = await render(<LoginPage />);
      await signIn();
      await vi.waitFor(() =>
        expect(screen.container.textContent).toContain("Confirm with a passkey"),
      );
      expect(calls, `here ${here}`).toEqual(["/api/v1/auth/login"]);
      expect(screen.container.querySelector("input[autocomplete=one-time-code]")).toBeNull();
      expect(screen.container.querySelector("input[type=password]")).toBeNull();
      const button = [...screen.container.querySelectorAll("button")].find(
        (b) => b.textContent === "Sign in with a passkey",
      );
      expect(!!button, `here ${here}`).toBe(here);
      expect(screen.container.textContent!.includes("panel.example.com"), `here ${here}`).toBe(
        !here,
      );
      expect(screen.container.textContent).toContain("reset-2fa");
      await userEvent.click(page.getByRole("button", { name: /Another account/ }));
      await vi.waitFor(() =>
        expect(screen.container.querySelector("input[type=password]")).not.toBeNull(),
      );
      vi.unstubAllGlobals();
      calls.length = 0;
    }
  });

  it("still shows the code step while TOTP is on", async () => {
    await page.viewport(1440, 900);
    stub("totp");
    await using screen = await render(<LoginPage />);
    await signIn();
    await vi.waitFor(() =>
      expect(screen.container.querySelector("input[autocomplete=one-time-code]")).not.toBeNull(),
    );
    expect(calls).toEqual(["/api/v1/auth/login"]);
  });
});
