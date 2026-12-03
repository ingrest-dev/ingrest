import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { BackupStorage } from "@/api/gen";
import { render } from "../../../test/render";
import StorageSheet from "./StorageSheet";
import providers from "./providers.fixture.json";

type Sent = { method: string; path: string; body: Record<string, unknown> };
let sent: Sent[] = [];
let starts = 0;
let firstQuestion: Record<string, unknown> | null = null;
let notice = "";

const command = 'rclone authorize "drive" "eyJjbGllbnRfaWQiOiJjaWQifQ"';
const token = '{"access_token":"ya29","refresh_token":"1//r"}';
const signIn = "https://accounts.example.com/o/oauth2/auth?client_id=cid&state=s1";
const callbackQ = {
  name: "config_callback",
  help: "Open the link …",
  link: signIn,
  callback: true,
  required: true,
};
const goodCallback = "http://127.0.0.1:53682/?state=s1&code=4%2F0Ab";

const driveStored = {
  id: "s9",
  name: "gdrive",
  kind: "rclone",
  provider: "drive",
  backend: "drive",
  path: "backups",
  options: { client_id: "cid.apps.googleusercontent.com" },
  secret_options: ["client_secret"],
  encrypt: true,
  has_secret: true,
  auth: {
    error: "the panel was restored from a backup",
    at: "2026-11-14T00:00:00Z",
    reconnect: true,
  },
  created_at: "2026-11-08T00:00:00Z",
} as unknown as BackupStorage;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function Host({ storage }: { storage?: BackupStorage }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open
      </button>
      <StorageSheet open={open} onOpenChange={setOpen} storage={storage} />
    </>
  );
}

function sheet() {
  return document.querySelector<HTMLElement>('[data-slot="sheet-content"]');
}

function block() {
  return sheet()?.querySelector<HTMLElement>('[data-slot="storage-connect"]') ?? null;
}

function text() {
  return block()?.textContent ?? "";
}

beforeEach(() => {
  sent = [];
  starts = 0;
  firstQuestion = null;
  notice = "";
  vi.stubGlobal("fetch", async (req: Request) => {
    const url = new URL(req.url);
    if (url.pathname.endsWith("/backups/providers")) return respond({ items: providers });
    if (req.method === "GET") return respond({});
    const body =
      req.method === "DELETE" ? {} : ((await req.clone().json()) as Record<string, unknown>);
    sent.push({ method: req.method, path: url.pathname, body });
    if (req.method === "DELETE") return new Response(null, { status: 204 });
    if (url.pathname.endsWith("/backups/storages/connect")) {
      starts++;
      return respond({
        session: `c${starts}`,
        done: false,
        question: firstQuestion ?? { name: "config_token", help: "Execute …", command },
        notice: notice || undefined,
      });
    }
    if (url.pathname.endsWith("/backups/storages/test")) {
      if (body.connect) return respond({ ok: true });
      return respond(
        {
          status: 422,
          detail: "validation failed",
          errors: [
            { location: "body.connect", message: "connect the storage to its account first" },
          ],
        },
        422,
      );
    }
    const m = url.pathname.match(/\/connect\/(c\d+)\/answer$/);
    if (m) {
      if (firstQuestion && body.answer !== goodCallback)
        return respond({
          session: m[1],
          done: false,
          question: callbackQ,
          error: "this address belongs to another sign-in attempt",
        });
      if (body.answer === "bad")
        return respond({
          session: m[1],
          done: false,
          question: { name: "config_token", help: "Execute …", command },
          error: "Couldn't decode response",
        });
      if (body.answer === token)
        return respond({
          session: m[1],
          done: false,
          question: {
            name: "config_change_team_drive",
            help: "Configure this as a Shared Drive (Team Drive)?",
            type: "bool",
            default: "false",
            choices: [
              { value: "true", help: "Yes" },
              { value: "false", help: "No" },
            ],
          },
        });
      return respond({ session: m[1], done: true });
    }
    return respond({ ...driveStored, auth: undefined, name: body.name });
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("storage connection", () => {
  it("connects a new OAuth storage step by step and keeps the session only for the same account", async () => {
    await using screen = await render(<Host />);
    await screen.getByRole("button", { name: "open" }).click();
    await vi.waitFor(() => expect(sheet()).not.toBeNull());
    const picker = screen.getByRole("combobox", { name: "Provider" });
    await picker.click();
    await screen.getByPlaceholder("Search providers…").fill("google drive");
    await screen.getByRole("option", { name: /Google Drive/ }).click();
    await vi.waitFor(() => expect(block()).not.toBeNull());

    const answers = () => sent.filter((s) => s.path.endsWith("/answer")).map((s) => s.body.answer);
    const invariants = (step: string, connected: boolean) => {
      expect(text(), step).toContain(connected ? "Connected. Save" : "Not connected yet.");
      expect(
        sent.filter((s) => s.path.endsWith("/backups/storages")),
        step,
      ).toHaveLength(0);
      expect(text().includes("Redirect URI to add to the app"), step).toBe(
        !text().includes("Result of rclone authorize"),
      );
    };
    expect(text()).toContain("Google Cloud console");
    expect(text()).toContain("http://127.0.0.1:53682/");
    await screen.getByLabelText("Client ID").fill("cid.apps.googleusercontent.com");
    await screen.getByLabelText("Client secret").fill("csecret");
    invariants("provider picked", false);

    await screen.getByRole("button", { name: "Connect", exact: true }).click();
    await vi.waitFor(() => expect(text()).toContain(command));
    expect(sent[0].body).toMatchObject({
      kind: "rclone",
      provider: "drive",
      options: { client_id: "cid.apps.googleusercontent.com" },
      secret_options: { client_secret: "csecret" },
    });
    expect(sent[0].body.storage).toBeUndefined();
    expect(text()).toContain("stays in your shell history");
    invariants("token question", false);

    const result = screen.getByLabelText("Result of rclone authorize");
    await result.fill("bad");
    await screen.getByRole("button", { name: "Continue" }).click();
    await vi.waitFor(() => expect(text()).toContain("Couldn't decode response"));
    invariants("bad answer", false);

    await screen.getByRole("button", { name: "Cancel" }).first().click();
    await vi.waitFor(() => expect(text()).not.toContain(command));
    invariants("cancel", false);

    await screen.getByRole("button", { name: "Connect", exact: true }).click();
    await vi.waitFor(() => expect(text()).toContain(command));
    await screen.getByLabelText("Result of rclone authorize").fill(token);
    await screen.getByRole("button", { name: "Continue" }).click();
    await vi.waitFor(() => expect(text()).toContain("Shared Drive"));
    expect(block()!.querySelector("#bs-connect-answer")!.textContent).toContain("false");
    await screen.getByRole("button", { name: "Continue" }).click();
    await vi.waitFor(() => expect(text()).toContain("Connected. Save"));
    expect(answers()).toEqual(["bad", token, "false"]);
    invariants("done", true);

    const id = screen.getByLabelText("Client ID");
    await id.fill("other.apps.googleusercontent.com");
    await vi.waitFor(() => expect(text()).toContain("Not connected yet."));
    invariants("account changed", false);
    await id.fill("cid.apps.googleusercontent.com");
    await vi.waitFor(() => expect(text()).toContain("Connected. Save"));
    await screen.getByLabelText("Remote directory").fill("backups");
    invariants("path changed", true);

    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent.at(-1)!.path).toMatch(/\/backups\/storages$/));
    expect(sent.at(-1)!.body).toMatchObject({ provider: "drive", path: "backups", connect: "c2" });
    await vi.waitFor(() => expect(sheet()).toBeNull());

    await screen.getByRole("button", { name: "open" }).click();
    await vi.waitFor(() => expect(sheet()).not.toBeNull());
    await vi.waitFor(() =>
      expect(screen.getByRole("combobox", { name: "Provider" }).element()).toHaveTextContent(
        "S3-compatible",
      ),
    );
    expect(block()).toBeNull();
  });

  it("drops the not-connected error once the connection is done", async () => {
    await using screen = await render(<Host />);
    await screen.getByRole("button", { name: "open" }).click();
    await vi.waitFor(() => expect(sheet()).not.toBeNull());
    await screen.getByRole("combobox", { name: "Provider" }).click();
    await screen.getByPlaceholder("Search providers…").fill("google drive");
    await screen.getByRole("option", { name: /Google Drive/ }).click();
    await vi.waitFor(() => expect(block()).not.toBeNull());
    await screen.getByLabelText("Client ID").fill("cid.apps.googleusercontent.com");
    await screen.getByLabelText("Client secret").fill("csecret");
    const stale = "connect the storage to its account first";
    const footer = () => sheet()!.querySelector('[data-slot="sheet-footer"]')!.textContent ?? "";

    await screen.getByRole("button", { name: "Test", exact: true }).click();
    await vi.waitFor(() => expect(text()).toContain(stale));
    expect(text()).toContain("Not connected yet.");

    await screen.getByRole("button", { name: "Connect", exact: true }).click();
    await vi.waitFor(() => expect(text()).toContain(command));
    expect(text(), "connection started").not.toContain(stale);
    await screen.getByLabelText("Result of rclone authorize").fill("ok");
    await screen.getByRole("button", { name: "Continue" }).click();
    await vi.waitFor(() => expect(text()).toContain("Connected. Save"));
    expect(text(), "connected").not.toContain(stale);

    await screen.getByRole("button", { name: "Test", exact: true }).click();
    await vi.waitFor(() =>
      expect(sent.filter((s) => s.path.endsWith("/storages/test"))).toHaveLength(2),
    );
    expect(sent.at(-1)!.body).toMatchObject({ connect: "c1" });
    expect(text(), "tested").not.toContain(stale);
    expect(text()).toContain("Connected. Save");
    expect(footer()).toContain("Save");
  });

  it("connects by the sign-in link and the address from the browser", async () => {
    firstQuestion = callbackQ;
    await using screen = await render(<Host />);
    await screen.getByRole("button", { name: "open" }).click();
    await vi.waitFor(() => expect(sheet()).not.toBeNull());
    await screen.getByRole("combobox", { name: "Provider" }).click();
    await screen.getByPlaceholder("Search providers…").fill("google drive");
    await screen.getByRole("option", { name: /Google Drive/ }).click();
    await vi.waitFor(() => expect(block()).not.toBeNull());
    await screen.getByLabelText("Client ID").fill("cid.apps.googleusercontent.com");
    await screen.getByLabelText("Client secret").fill("csecret");
    const field = () => block()!.querySelector<HTMLInputElement>("#bs-connect-answer");
    const link = () => block()!.querySelector<HTMLAnchorElement>('a[target="_blank"]');
    const next = () => screen.getByRole("button", { name: "Continue" });
    const invariants = (step: string, waiting: boolean) => {
      expect(text().includes("No rclone is needed"), step).toBe(waiting);
      expect(text().includes("rclone authorize"), step).toBe(false);
      expect(!!field(), step).toBe(waiting);
      if (waiting) {
        expect(link()?.href, step).toBe(signIn);
        expect(link()?.rel, step).toContain("noopener");
        expect(text(), step).toContain(signIn);
        expect(field()!.placeholder, step).toContain("127.0.0.1:53682");
      }
      expect(
        sent.filter((x) => x.path.endsWith("/backups/storages")),
        step,
      ).toHaveLength(0);
    };

    await screen.getByRole("button", { name: "Connect", exact: true }).click();
    await vi.waitFor(() => expect(field()).not.toBeNull());
    invariants("link shown", true);
    expect(text()).toContain("Address from the browser");
    expect(next().element()).toBeDisabled();

    await screen
      .getByLabelText("Address from the browser")
      .fill("http://127.0.0.1:53682/?state=old&code=x");
    await next().click();
    await vi.waitFor(() => expect(text()).toContain("another sign-in attempt"));
    invariants("wrong address", true);
    expect(text()).toContain("Not connected yet.");

    await screen.getByLabelText("Address from the browser").fill(goodCallback);
    await next().click();
    await vi.waitFor(() => expect(text()).toContain("Connected. Save"));
    invariants("connected", false);
    expect(text()).not.toContain("another sign-in attempt");
    expect(sent.filter((x) => x.path.endsWith("/answer")).map((x) => x.body.answer)).toEqual([
      "http://127.0.0.1:53682/?state=old&code=x",
      goodCallback,
    ]);

    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent.at(-1)!.path).toMatch(/\/backups\/storages$/));
    expect(sent.at(-1)!.body).toMatchObject({ provider: "drive", connect: "c1" });
  });

  it("frees the sign-in page on cancel and when the form closes, not after the connection", async () => {
    firstQuestion = callbackQ;
    await using screen = await render(<Host />);
    const deleted = () =>
      sent.filter((x) => x.method === "DELETE").map((x) => x.path.split("/").pop());
    const field = () => block()?.querySelector<HTMLInputElement>("#bs-connect-answer") ?? null;
    const openDrive = async () => {
      await screen.getByRole("button", { name: "open" }).click();
      await vi.waitFor(() => expect(sheet()).not.toBeNull());
      await screen.getByRole("combobox", { name: "Provider" }).click();
      await screen.getByPlaceholder("Search providers…").fill("google drive");
      await screen.getByRole("option", { name: /Google Drive/ }).click();
      await vi.waitFor(() => expect(block()).not.toBeNull());
      await screen.getByLabelText("Client ID").fill("cid.apps.googleusercontent.com");
      await screen.getByLabelText("Client secret").fill("csecret");
    };
    const connect = async () => {
      await screen.getByRole("button", { name: "Connect", exact: true }).click();
      await vi.waitFor(() => expect(field()).not.toBeNull());
    };
    const closeSheet = async () => {
      const footer = sheet()!.querySelector<HTMLElement>('[data-slot="sheet-footer"]')!;
      [...footer.querySelectorAll("button")].find((b) => b.textContent === "Cancel")!.click();
      await vi.waitFor(() => expect(sheet()).toBeNull());
    };

    await openDrive();
    await connect();
    expect(deleted(), "waiting").toEqual([]);
    await screen.getByRole("button", { name: "Cancel" }).first().click();
    await vi.waitFor(() => expect(field()).toBeNull());
    await vi.waitFor(() => expect(deleted(), "wizard cancel").toEqual(["c1"]));

    await connect();
    await closeSheet();
    await vi.waitFor(() => expect(deleted(), "form closed while waiting").toEqual(["c1", "c2"]));

    await openDrive();
    await connect();
    await screen.getByLabelText("Address from the browser").fill(goodCallback);
    await screen.getByRole("button", { name: "Continue" }).click();
    await vi.waitFor(() => expect(text()).toContain("Connected. Save"));
    await closeSheet();
    await new Promise((r) => setTimeout(r, 300));
    expect(deleted(), "connected, then closed").toEqual(["c1", "c2"]);
  });

  it("explains why it falls back to the rclone command", async () => {
    notice =
      "Sign-in by link is unavailable (another connection on this server is waiting for its browser sign-in): run the command instead.";
    await using screen = await render(<Host />);
    await screen.getByRole("button", { name: "open" }).click();
    await vi.waitFor(() => expect(sheet()).not.toBeNull());
    await screen.getByRole("combobox", { name: "Provider" }).click();
    await screen.getByPlaceholder("Search providers…").fill("google drive");
    await screen.getByRole("option", { name: /Google Drive/ }).click();
    await vi.waitFor(() => expect(block()).not.toBeNull());
    await screen.getByLabelText("Client ID").fill("cid.apps.googleusercontent.com");
    await screen.getByLabelText("Client secret").fill("csecret");
    await screen.getByRole("button", { name: "Connect", exact: true }).click();
    await vi.waitFor(() => expect(text()).toContain(command));
    expect(text()).toContain("another connection on this server");
    expect(text()).not.toContain("Address from the browser");
    expect(text()).toContain("Result of rclone authorize");
  });

  it("asks to connect a stored storage again and sends no session when only the name changes", async () => {
    await using screen = await render(<Host storage={driveStored} />);
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "open" }).click();
      await vi.waitFor(() => expect(block()).not.toBeNull());
      expect(text()).toContain("must be connected again: the panel was restored");
      expect(text()).toContain("Not connected yet.");
      await screen.getByLabelText("Name", { exact: true }).fill(`gdrive${round}`);
      await screen.getByRole("button", { name: "Save" }).click();
      await vi.waitFor(() => expect(sent.at(-1)?.method).toBe("PUT"));
      expect(sent.at(-1)!.body.connect).toBeUndefined();
      await vi.waitFor(() => expect(sheet()).toBeNull());
    }

    await screen.getByRole("button", { name: "open" }).click();
    await vi.waitFor(() => expect(block()).not.toBeNull());
    await screen.getByRole("button", { name: "Connect again" }).click();
    await vi.waitFor(() => expect(text()).toContain(command));
    expect(sent.at(-1)!.body.storage).toBe("s9");
    await screen.getByLabelText("Result of rclone authorize").fill("ok");
    await screen.getByRole("button", { name: "Continue" }).click();
    await vi.waitFor(() => expect(text()).toContain("Connected. Save"));
    expect(text()).not.toContain("must be connected again");
    await screen.getByLabelText("Client secret").fill("new-secret");
    await vi.waitFor(() => expect(text()).toContain("The account settings changed"));
    await screen.getByLabelText("Client secret").fill("");
    await vi.waitFor(() => expect(text()).toContain("Connected. Save"));
    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent.at(-1)?.method).toBe("PUT"));
    expect(sent.at(-1)!.body).toMatchObject({ connect: `c${starts}` });
    expect(sent.at(-1)!.body.secret_options).toBeUndefined();
  });

  it("does not take a connection for settings changed while it ran", async () => {
    await using screen = await render(<Host />);
    await screen.getByRole("button", { name: "open" }).click();
    await vi.waitFor(() => expect(sheet()).not.toBeNull());
    await screen.getByRole("combobox", { name: "Provider" }).click();
    await screen.getByPlaceholder("Search providers…").fill("google drive");
    await screen.getByRole("option", { name: /Google Drive/ }).click();
    await vi.waitFor(() => expect(block()).not.toBeNull());
    await screen.getByLabelText("Client ID").fill("cid.apps.googleusercontent.com");
    await screen.getByLabelText("Client secret").fill("csecret");
    await screen.getByRole("button", { name: "Connect", exact: true }).click();
    await vi.waitFor(() => expect(text()).toContain(command));
    await screen.getByLabelText("Client ID").fill("other.apps.googleusercontent.com");
    await screen.getByLabelText("Result of rclone authorize").fill("ok");
    await screen.getByRole("button", { name: "Continue" }).click();
    await vi.waitFor(() => expect(text()).not.toContain(command));
    expect(text()).toContain("Not connected yet.");
    await screen.getByLabelText("Client ID").fill("cid.apps.googleusercontent.com");
    await vi.waitFor(() => expect(text()).toContain("Connected. Save"));

    await screen.getByRole("combobox", { name: "Provider" }).click();
    await screen.getByPlaceholder("Search providers…").fill("proton");
    await screen.getByRole("option", { name: /Proton Drive/ }).click();
    await vi.waitFor(() => expect(text()).toContain("Proton password"));
    expect(text()).toContain("Not connected yet.");
    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent.at(-1)!.path).toMatch(/\/backups\/storages$/));
    expect(sent.at(-1)!.body.connect).toBeUndefined();
  });
});
