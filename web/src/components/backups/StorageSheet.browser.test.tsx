import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { BackupStorage, BackupStorageInput } from "@/api/gen";
import { render } from "../../../test/render";
import StorageSheet from "./StorageSheet";
import providers from "./providers.fixture.json";

const stored = {
  id: "s1",
  name: "offsite",
  kind: "s3",
  endpoint: "https://s3.example.com",
  bucket: "bk",
  region: "",
  has_secret: true,
  created_at: "2026-11-08T00:00:00Z",
} as unknown as BackupStorage;

const dav = {
  id: "s2",
  name: "dav",
  kind: "rclone",
  provider: "webdav",
  backend: "webdav",
  path: "backups",
  options: { url: "https://dav.example.com", user: "u" },
  secret_options: ["pass"],
  encrypt: false,
  has_secret: true,
  created_at: "2026-11-08T00:00:00Z",
} as unknown as BackupStorage;

let sent: { method: string; path: string; body: BackupStorageInput }[] = [];

function respond(body: unknown) {
  return new Response(JSON.stringify(body), {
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

async function assertSheet() {
  const el = await vi.waitFor(() => {
    expect(sheet()).not.toBeNull();
    return sheet()!;
  });
  expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
  const buttons = [...el.querySelectorAll<HTMLElement>('[data-slot="sheet-footer"] button')];
  expect(buttons.map((b) => b.textContent)).toEqual(["Test", "Cancel", "Save"]);
  expect(buttons.map((b) => b.getBoundingClientRect().height)).toEqual([32, 32, 32]);
  return el;
}

function input(id: string) {
  return sheet()?.querySelector<HTMLInputElement>(`#${id}`) ?? null;
}

function options() {
  return [...document.querySelectorAll<HTMLElement>('[role="option"]')].map(
    (o) => o.querySelector("span span")?.textContent,
  );
}

beforeEach(() => {
  sent = [];
  vi.stubGlobal("fetch", async (req: Request) => {
    const url = new URL(req.url);
    if (url.pathname.endsWith("/backups/providers")) return respond({ items: providers });
    if (req.method !== "GET")
      sent.push({
        method: req.method,
        path: url.pathname,
        body: await req.clone().json(),
      });
    return respond({});
  });
});
afterEach(() => vi.unstubAllGlobals());

describe("backup storage sheet", () => {
  it.each([
    ["create", undefined, ""],
    ["edit", stored, "offsite"],
  ])("%s: cancel drops the edit and reopening shows the stored values", async (_, s, want) => {
    await using screen = await render(<Host storage={s} />);
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "open" }).click();
      await assertSheet();
      const name = screen.getByLabelText("Name", { exact: true });
      await expect.element(name).toHaveValue(want);
      await name.fill("changed");
      await expect.element(name).toHaveValue("changed");
      await screen.getByRole("button", { name: "Cancel" }).click();
      await vi.waitFor(() => expect(sheet()).toBeNull());
    }
  });

  it("picks providers by search and switches their fields", async () => {
    await using screen = await render(<Host />);
    await screen.getByRole("button", { name: "open" }).click();
    await assertSheet();
    const picker = screen.getByRole("combobox", { name: "Provider" });
    await expect.element(picker).toHaveTextContent("S3-compatible");
    await vi.waitFor(() => expect(input("bs-endpoint")).not.toBeNull());

    await picker.click();
    await vi.waitFor(() => expect(options()).toHaveLength(providers.length));
    const popup = document.querySelector<HTMLElement>('[data-slot="popover-content"]')!;
    const box = popup.getBoundingClientRect();
    expect(box.left).toBeGreaterThanOrEqual(0);
    expect(box.right).toBeLessThanOrEqual(window.innerWidth);
    await screen.getByPlaceholder("Search providers…").fill("cloud drive");
    await vi.waitFor(() =>
      expect(options()).toEqual([
        "Nextcloud",
        "MEGA",
        "Google Drive",
        "Jottacloud",
        "Proton Drive",
      ]),
    );
    await screen.getByPlaceholder("Search providers…").fill("next");
    await vi.waitFor(() => expect(options()).toEqual(["Nextcloud"]));
    await screen.getByRole("option", { name: /Nextcloud/ }).click();
    await expect.element(picker).toHaveTextContent("Nextcloud");
    await vi.waitFor(() => expect(input("bs-endpoint")).toBeNull());
    for (const id of ["bs-opt-url", "bs-opt-user", "bs-opt-pass", "bs-rcpath"])
      expect(input(id), id).not.toBeNull();
    expect(sheet()!.textContent).not.toContain("optional");
    const encrypt = screen.getByRole("switch", {
      name: /Encrypt archive sets/,
    });
    await expect.element(encrypt).toBeChecked();

    const choose = async (search: string, name: RegExp) => {
      await picker.click();
      await screen.getByPlaceholder("Search providers…").fill(search);
      await screen.getByRole("option", { name }).click();
      await vi.waitFor(() => expect(document.querySelector('[role="option"]')).toBeNull());
    };
    const fillNextcloud = async () => {
      await screen.getByLabelText("URL").fill("https://cloud.example.com/dav");
      await screen.getByLabelText("User").fill("u");
      await screen.getByLabelText("Password").fill("app-pass");
    };
    await fillNextcloud();

    await choose("mega", /MEGA/);
    await vi.waitFor(() => expect(input("bs-opt-url")).toBeNull());
    expect(input("bs-opt-user")!.value).toBe("");
    expect(input("bs-opt-pass")!.value).toBe("");

    await choose("nextcloud", /Nextcloud/);
    await fillNextcloud();
    await choose("webdav", /^WebDAV/);
    await expect.element(picker).toHaveTextContent("WebDAV");
    await vi.waitFor(() => expect(input("bs-opt-bearer_token")).not.toBeNull());
    expect(input("bs-opt-url")!.value).toBe("https://cloud.example.com/dav");
    expect(input("bs-opt-pass")!.value).toBe("app-pass");
    await expect.element(encrypt).not.toBeChecked();
    await screen.getByLabelText(/^Server software/).fill("other");
    await screen.getByLabelText(/^Bearer token/).fill("tok");

    await choose("nextcloud", /Nextcloud/);
    await vi.waitFor(() => expect(input("bs-opt-bearer_token")).toBeNull());
    await expect.element(encrypt).toBeChecked();
    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0].body).toEqual({
      name: "Nextcloud",
      kind: "rclone",
      provider: "nextcloud",
      path: "",
      options: { url: "https://cloud.example.com/dav", user: "u" },
      secret_options: { pass: "app-pass" },
      encrypt: true,
    });
  });

  it("sets the bucket in the host name only for S3-compatible and keeps it on edit", async () => {
    await using screen = await render(<Host />);
    await screen.getByRole("button", { name: "open" }).click();
    await assertSheet();
    const vhost = () => screen.getByRole("switch", { name: /Bucket in the host name/ });
    await expect.element(vhost()).not.toBeChecked();
    await vhost().click();
    await expect.element(vhost()).toBeChecked();
    const picker = screen.getByRole("combobox", { name: "Provider" });
    const choose = async (search: string, name: RegExp) => {
      await picker.click();
      await screen.getByPlaceholder("Search providers…").fill(search);
      await screen.getByRole("option", { name }).click();
      await vi.waitFor(() => expect(document.querySelector('[role="option"]')).toBeNull());
    };
    await choose("r2", /Cloudflare R2/);
    await vi.waitFor(() => expect(sheet()!.textContent).not.toContain("Bucket in the host name"));
    await choose("compatible", /S3-compatible/);
    await expect.element(vhost()).not.toBeChecked();
    await vhost().click();
    await screen.getByLabelText("Endpoint").fill("https://s3.eu-central-1.example.com");
    await screen.getByLabelText("Bucket / path").fill("ingrest");
    await screen.getByLabelText("Access key").fill("ak");
    await screen.getByLabelText("Secret key").fill("sk");
    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0].body).toMatchObject({
      kind: "s3",
      provider: "s3",
      virtual_host: true,
    });
  });

  it("shows the stored bucket addressing after cancel and saves the change", async () => {
    const oss = {
      ...stored,
      provider: "s3",
      virtual_host: true,
    } as BackupStorage;
    await using screen = await render(<Host storage={oss} />);
    const vhost = () => screen.getByRole("switch", { name: /Bucket in the host name/ });
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "open" }).click();
      await assertSheet();
      await expect.element(vhost()).toBeChecked();
      await vhost().click();
      await expect.element(vhost()).not.toBeChecked();
      if (round === 0) {
        await screen.getByRole("button", { name: "Cancel" }).click();
        await vi.waitFor(() => expect(sheet()).toBeNull());
      }
    }
    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({
      method: "PUT",
      body: { virtual_host: false },
    });
    expect(sent[0].body).not.toHaveProperty("access_key");
  });

  it("keeps stored secrets until the address changes", async () => {
    await using screen = await render(<Host storage={dav} />);
    await screen.getByRole("button", { name: "open" }).click();
    await assertSheet();
    const picker = screen.getByRole("combobox", { name: "Provider" });
    await expect.element(picker).toHaveTextContent("WebDAV");
    await expect.element(picker).toBeDisabled();
    const pass = () => input("bs-opt-pass")!;
    await vi.waitFor(() => expect(pass().placeholder).toBe("Keep the current value"));
    expect(input("bs-opt-bearer_token")!.placeholder).toBe("");
    const notice = "Changing the address clears the stored passwords and keys";
    expect(sheet()!.textContent).not.toContain(notice);
    await expect.element(screen.getByRole("switch", { name: /Encrypt/ })).toBeDisabled();

    const url = screen.getByLabelText(/^URL/);
    await url.fill("https://other.example.com");
    await vi.waitFor(() => expect(pass().placeholder).toBe(""));
    expect(sheet()!.textContent).toContain(notice);
    await url.fill("https://dav.example.com ");
    await vi.waitFor(() => expect(pass().placeholder).toBe("Keep the current value"));
    expect(sheet()!.textContent).not.toContain(notice);

    await screen.getByLabelText("Remote directory").fill("backups2");
    expect(pass().placeholder).toBe("Keep the current value");
    await screen.getByLabelText(/^User/).fill("u2");
    await vi.waitFor(() => expect(pass().placeholder).toBe(""));
    await screen.getByLabelText(/^User/).fill("u");
    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({
      method: "PUT",
      path: expect.stringMatching(/\/backups\/storages\/s2$/),
      body: {
        name: "dav",
        kind: "rclone",
        provider: "webdav",
        path: "backups2",
        options: { url: "https://dav.example.com", user: "u" },
      },
    });
  });

  it("protects an S3 storage, drops the mode for a provider without it and keeps it on edit", async () => {
    const tested: BackupStorageInput[] = [];
    vi.stubGlobal("fetch", async (req: Request) => {
      const url = new URL(req.url);
      if (url.pathname.endsWith("/backups/providers")) return respond({ items: providers });
      if (req.method === "GET") return respond({});
      const body = await req.clone().json();
      if (url.pathname.endsWith("/backups/storages/test")) {
        tested.push(body);
        return respond({
          ok: true,
          protection: {
            state: "failed",
            hidden_bytes: 0,
            checked_at: "2026-11-23T12:00:00Z",
            problems: [
              { code: "version_delete_allowed", detail: "s3:DeleteObjectVersion", blocker: true },
              { code: "no_history_limit", blocker: false },
            ],
          },
        });
      }
      sent.push({ method: req.method, path: url.pathname, body });
      return respond({ ...stored, ...body });
    });
    await using screen = await render(<Host />);
    await screen.getByRole("button", { name: "open" }).click();
    await assertSheet();
    const guard = () => screen.getByRole("switch", { name: /Protected storage/ });
    const picker = screen.getByRole("combobox", { name: "Provider" });
    const choose = async (search: string, name: RegExp) => {
      await picker.click();
      await screen.getByPlaceholder("Search providers…").fill(search);
      await screen.getByRole("option", { name }).click();
      await vi.waitFor(() => expect(document.querySelector('[role="option"]')).toBeNull());
    };
    await expect.element(guard()).not.toBeChecked();
    expect(sheet()!.textContent).not.toContain("arn:aws:s3:::");
    await guard().click();
    await expect.element(guard()).toBeChecked();
    await screen.getByLabelText("Bucket / path").fill("vault/backups");
    await vi.waitFor(() => expect(sheet()!.textContent).toContain("arn:aws:s3:::vault/*"));
    const policy = JSON.parse(
      sheet()!.querySelector("pre, [data-slot=code-block-content]")!.textContent!,
    );
    const denied = policy.Statement.filter((x: { Effect: string }) => x.Effect === "Deny");
    expect(denied.flatMap((x: { Action: string[] }) => x.Action)).toEqual(
      expect.arrayContaining([
        "s3:DeleteObjectVersion",
        "s3:PutLifecycleConfiguration",
        "s3:PutBucketVersioning",
        "s3:PutBucketPolicy",
      ]),
    );
    expect(sheet()!.textContent).toContain("delete noncurrent versions after 30 days");

    await choose("r2", /Cloudflare R2/);
    await vi.waitFor(() =>
      expect(sheet()!.textContent).toContain("Not available for this provider"),
    );
    expect(sheet()!.querySelector("#bs-protected")).toBeNull();
    expect(sheet()!.textContent).not.toContain("arn:aws:s3:::");

    await choose("compatible", /S3-compatible/);
    await expect.element(guard()).not.toBeChecked();
    await guard().click();
    await screen.getByLabelText("Endpoint").fill("https://s3.example.com");
    await screen.getByLabelText("Access key").fill("ak");
    await screen.getByLabelText("Secret key").fill("sk");
    await screen.getByRole("button", { name: "Test" }).click();
    await vi.waitFor(() => expect(tested).toHaveLength(1));
    expect(tested[0]).toMatchObject({ kind: "s3", bucket: "vault/backups", protected: true });
    await vi.waitFor(() =>
      expect(sheet()!.textContent).toContain(
        "The key can delete old versions (s3:DeleteObjectVersion).",
      ),
    );
    expect(sheet()!.textContent).toContain("Not protected");
    expect(sheet()!.textContent).toContain("No rule removes hidden versions");

    await guard().click();
    await vi.waitFor(() =>
      expect(sheet()!.textContent).not.toContain("The key can delete old versions"),
    );
    await guard().click();
    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ method: "POST", body: { kind: "s3", protected: true } });
  });

  it("shows the stored protected mode after cancel and turns it off", async () => {
    const safe = { ...stored, provider: "s3", protected: true } as BackupStorage;
    await using screen = await render(<Host storage={safe} />);
    const guard = () => screen.getByRole("switch", { name: /Protected storage/ });
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "open" }).click();
      await assertSheet();
      await expect.element(guard()).toBeChecked();
      await guard().click();
      await expect.element(guard()).not.toBeChecked();
      if (round === 0) {
        await screen.getByRole("button", { name: "Cancel" }).click();
        await vi.waitFor(() => expect(sheet()).toBeNull());
      }
    }
    await screen.getByRole("button", { name: "Save" }).click();
    await vi.waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toMatchObject({ method: "PUT", body: { protected: false } });
  });
});
