import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import { updateSession } from "@/session";
import { clearPanelRestore, markPanelRestore, panelRestoreMark } from "@/composables/panelRestore";
import { useRoute } from "@/lib/nav";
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

  it("says that the passkey is unknown instead of blaming the password", async () => {
    await page.viewport(1440, 900);
    updateSession({ passkeysEnabled: true, passkeyDomain: "panel.example.com" });
    vi.stubGlobal("fetch", async () =>
      Response.json({ code: "invalid_credentials", status: 401 }, { status: 401 }),
    );
    await using screen = await render(<LoginPage />);
    await signIn();
    await vi.waitFor(() =>
      expect(screen.container.textContent).toContain("Invalid username or password"),
    );
    await userEvent.click(page.getByRole("button", { name: "Sign in with a passkey" }));
    await vi.waitFor(() =>
      expect(screen.container.textContent).toContain("The panel does not know this passkey"),
    );
    expect(screen.container.textContent).not.toContain("Invalid username or password");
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

  it("names the account from the backup after a panel restore and opens Backups", async () => {
    await page.viewport(1440, 900);
    markPanelRestore({
      at: Date.now(),
      account: "olduser",
      set: "panel",
      setId: "s",
      snapshot: "2222bbbb",
    });
    vi.stubGlobal("fetch", async (input: Request) => {
      const path = new URL(input.url).pathname;
      calls.push(path);
      const body = path.endsWith("/login")
        ? { challenge: "c1", next: "none" }
        : { csrf_token: "t", authenticated: true };
      return new Response(JSON.stringify(body), {
        headers: { "Content-Type": "application/json" },
      });
    });
    function Where() {
      return <span data-testid="where">{useRoute().path}</span>;
    }
    try {
      await using screen = await render(
        <>
          <LoginPage />
          <Where />
        </>,
      );
      await expect
        .element(screen.getByText(/sign in with the account from it, olduser/))
        .toBeVisible();
      await signIn();
      await expect.element(screen.getByTestId("where")).toHaveTextContent("/backups");
      expect(panelRestoreMark()).toBeNull();
    } finally {
      clearPanelRestore();
    }
  });

  it("shows no restore notice without a panel restore", async () => {
    stub("totp");
    await using screen = await render(<LoginPage />);
    await expect.element(screen.getByLabelText("Username")).toBeVisible();
    expect(screen.container.textContent).not.toContain("restored from a backup");
  });
});
