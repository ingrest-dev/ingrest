import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { useState } from "react";
import { render } from "../../../test/render";
import PgConnection from "./PgConnection";
import PgExtensionsSheet from "./PgExtensionsSheet";

const endpoints = [
  {
    mode: "container",
    host: "ingrest-pg-main",
    port: 5432,
    url: "postgres://app@ingrest-pg-main:5432/app?sslmode=disable",
  },
];
const extensions = [
  { name: "pgcrypto", default_version: "1.3", comment: "cryptographic functions" },
  { name: "vector", default_version: "0.8.0", installed_version: "0.8.0", comment: "vectors" },
];

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

function Host() {
  const [conn, setConn] = useState({ open: false, created: false });
  const [ext, setExt] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setConn({ open: true, created: false })}>
        view
      </button>
      <button type="button" onClick={() => setConn({ open: true, created: true })}>
        created
      </button>
      <button type="button" onClick={() => setExt(true)}>
        ext
      </button>
      <PgConnection
        instanceId="i1"
        database="app"
        password={conn.created ? "s3cret" : ""}
        created={conn.created}
        open={conn.open}
        onOpenChange={(open) => setConn((c) => ({ ...c, open }))}
      />
      <PgExtensionsSheet
        instanceId="i1"
        database="app"
        curated={["pgcrypto"]}
        open={ext}
        onOpenChange={setExt}
      />
    </>
  );
}

const sheet = () => document.querySelector<HTMLElement>("[data-slot=sheet-content]");
const dialog = () => document.querySelector<HTMLElement>("[data-slot=dialog-content]");

async function closeAll() {
  await page.getByRole("button", { name: "Close" }).first().click();
  await expect.poll(() => !!sheet() || !!dialog()).toBe(false);
}

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request | string) => {
    const url = typeof input === "string" ? input : input.url;
    return respond(url.includes("extensions") ? { items: extensions } : { endpoints });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

describe("postgres database overlays", () => {
  for (const width of [1440, 400])
    it(`opens views as sheets and the one-time password as a dialog (${width})`, async () => {
      await page.viewport(width, 860);
      await using screen = await render(<Host />);
      const steps: [string, "sheet" | "dialog", string][] = [
        ["view", "sheet", "DATABASE_URL"],
        ["created", "dialog", "DATABASE_URL"],
        ["ext", "sheet", "pgcrypto"],
        ["view", "sheet", "DATABASE_URL"],
      ];
      for (const [button, kind, text] of steps) {
        await screen.getByRole("button", { name: button, exact: true }).click();
        await expect
          .poll(() => (kind === "sheet" ? sheet() : dialog())?.textContent ?? "")
          .toContain(text);
        expect(kind === "sheet" ? dialog() : sheet()).toBeNull();
        await closeAll();
      }
    });
});
