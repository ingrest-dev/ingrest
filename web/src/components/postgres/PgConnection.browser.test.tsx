import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { useEffect, useState } from "react";
import { render } from "../../../test/render";
import PgConnection from "./PgConnection";

const endpoints = [
  {
    mode: "container",
    host: "ingrest-pg-main",
    port: 5432,
    url: "postgres://app@ingrest-pg-main:5432/app?sslmode=disable",
  },
  {
    mode: "host",
    host: "127.0.0.1",
    port: 5432,
    url: "postgres://app@127.0.0.1:5432/app?sslmode=disable",
  },
  {
    mode: "ssh",
    host: "localhost",
    port: 15432,
    url: "postgres://app@localhost:15432/app?sslmode=disable",
    note: "ssh -L 15432:127.0.0.1:5432 <user>@<server>",
  },
  {
    mode: "pooler",
    host: "ingrest-pgb-main",
    port: 6432,
    url: "postgres://app@ingrest-pgb-main:6432/app?sslmode=disable",
  },
  {
    mode: "pooler_host",
    host: "127.0.0.1",
    port: 6432,
    url: "postgres://app@127.0.0.1:6432/app?sslmode=disable",
  },
];

function respond(body: unknown) {
  return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

function field(label: string) {
  const span = [...document.querySelectorAll<HTMLElement>("[role=dialog] span")].find(
    (s) => s.textContent === label,
  );
  return span?.parentElement?.querySelector("code")?.textContent ?? null;
}

function picked() {
  return document.querySelector("[role=dialog] [data-slot=select-value]")?.textContent ?? null;
}

function Opened() {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    const id = setTimeout(() => setOpen(true));
    return () => clearTimeout(id);
  }, []);
  return (
    <PgConnection
      instanceId="i1"
      database="app"
      password="s3cret"
      created
      open={open}
      onOpenChange={setOpen}
    />
  );
}

beforeEach(() => {
  vi.stubGlobal("fetch", async () => respond({ endpoints }));
});
afterEach(() => {
  vi.unstubAllGlobals();
});

describe("connection dialog", () => {
  it("keeps the picked path visible at phone width and fills the password", async () => {
    await page.viewport(400, 860);
    await using screen = await render(<Opened />);
    const trigger = screen.getByRole("combobox", { name: "Connection path" });
    await expect.poll(() => picked()).toBe("From a container");
    (trigger.element() as HTMLElement).click();
    const option = screen.getByRole("option", { name: "Pooler, from the host" });
    await expect.element(option).toBeVisible();
    (option.element() as HTMLElement).click();
    await expect.poll(() => picked()).toBe("Pooler, from the host");
    const box = trigger.element().getBoundingClientRect();
    const dialog = screen.getByRole("dialog").element().getBoundingClientRect();
    expect(box.left).toBeGreaterThanOrEqual(dialog.left);
    expect(box.right).toBeLessThanOrEqual(dialog.right);
    await expect.poll(() => field("Host")).toBe("127.0.0.1:6432");
    expect(field("DATABASE_URL")).toBe("postgres://app:s3cret@127.0.0.1:6432/app?sslmode=disable");
    expect(field("SSH tunnel")).toBeNull();
  });
});
