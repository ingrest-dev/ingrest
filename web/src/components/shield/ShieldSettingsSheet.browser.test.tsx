import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import { render } from "../../../test/render";
import ShieldSettingsSheet from "./ShieldSettingsSheet";

const autoban = {
  enabled: false,
  ban_ttl: 86400,
  window: 600,
  blocks: 10,
  limited: 30,
  errors: 100,
  escalate: true,
};

let serverAutoban = { ...autoban };
let fingerprints = false;
let bits = 17;
let failFingerprints = false;
let locked = false;
let lockedFingerprints = false;
const calls: { method: string; path: string; body: unknown }[] = [];

function json(data: unknown) {
  return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
}

beforeEach(() => {
  calls.length = 0;
  serverAutoban = { ...autoban };
  fingerprints = false;
  bits = 17;
  failFingerprints = false;
  locked = false;
  lockedFingerprints = false;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    const body = await input.json().catch(() => null);
    calls.push({ method: input.method, path, body });
    if (input.method === "PUT" && path === "/api/v1/shield/challenge") {
      bits = (body as { bits: number }).bits;
      return json({ changed: true, conflicts: [] });
    }
    if (input.method === "PUT" && path === "/api/v1/shield/fingerprints") {
      if (failFingerprints)
        return new Response(
          JSON.stringify({
            status: 500,
            title: "Internal Server Error",
            detail: "edge reload failed",
          }),
          {
            status: 500,
            headers: { "Content-Type": "application/problem+json" },
          },
        );
      if (lockedFingerprints)
        return Response.json({ status: 403, code: "sudo_required" }, { status: 403 });
      fingerprints = (body as { enabled: boolean }).enabled;
      return json({ changed: true, conflicts: [] });
    }
    if (path === "/api/v1/shield/autoban") {
      if (input.method === "PUT") {
        if (locked) return Response.json({ status: 403, code: "sudo_required" }, { status: 403 });
        serverAutoban = body as typeof autoban;
      }
      return json(serverAutoban);
    }
    if (path === "/api/v1/shield")
      return json({
        fingerprints,
        challenge: { bits, ttl: 86400 },
        rules: [],
        sites: [],
        presets: [],
        waf: { sites: {}, exclusions: [], available: true, module: true },
        geoip: { country: false, asn: false },
      });
    return json({});
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function Harness() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open
      </button>
      <ShieldSettingsSheet open={open} onOpenChange={setOpen} />
    </>
  );
}

const puts = () =>
  calls.filter((c) => c.method === "PUT" && c.path === "/api/v1/shield/fingerprints");

async function openSheet(screen: Awaited<ReturnType<typeof render>>) {
  await userEvent.click(screen.getByText("open"));
  const sw = page.getByRole("switch", { name: "TLS fingerprints" });
  await vi.waitFor(() => expect(sw.element()).not.toBeDisabled());
  return sw;
}

async function save() {
  const n = calls.filter((c) => c.method === "PUT" && c.path === "/api/v1/shield/autoban").length;
  await userEvent.click(page.getByRole("button", { name: "Save" }));
  await vi.waitFor(() =>
    expect(
      calls.filter((c) => c.method === "PUT" && c.path === "/api/v1/shield/autoban"),
    ).toHaveLength(n + 1),
  );
  await vi.waitFor(() =>
    expect(page.getByRole("switch", { name: "TLS fingerprints" }).query()).toBeNull(),
  );
}

describe("ShieldSettingsSheet TLS fingerprints", () => {
  it("turns fingerprints on, keeps them, then off", async () => {
    await using screen = await render(<Harness />);
    let sw = await openSheet(screen);
    expect(sw.element().getAttribute("aria-checked")).toBe("false");
    await save();
    expect(puts()).toHaveLength(0);

    sw = await openSheet(screen);
    await userEvent.click(sw);
    await vi.waitFor(() => expect(sw.element().getAttribute("aria-checked")).toBe("true"));
    await save();
    expect(puts().map((c) => c.body)).toEqual([{ enabled: true }]);

    sw = await openSheet(screen);
    await vi.waitFor(() => expect(sw.element().getAttribute("aria-checked")).toBe("true"));
    await save();
    expect(puts()).toHaveLength(1);

    sw = await openSheet(screen);
    await vi.waitFor(() => expect(sw.element().getAttribute("aria-checked")).toBe("true"));
    await userEvent.click(sw);
    await save();
    expect(puts().map((c) => c.body)).toEqual([{ enabled: true }, { enabled: false }]);
  });

  it("refreshes Shield state when a later step of the save fails", async () => {
    failFingerprints = true;
    await using screen = await render(<Harness />);
    const sw = await openSheet(screen);
    await userEvent.fill(page.getByLabelText("Difficulty, bits"), "18");
    await userEvent.click(sw);
    const reads = () =>
      calls.filter((c) => c.method === "GET" && c.path === "/api/v1/shield").length;
    const autobanReads = () =>
      calls.filter((c) => c.method === "GET" && c.path === "/api/v1/shield/autoban").length;
    const before = reads();
    const autobanBefore = autobanReads();
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(document.body.textContent).toContain("edge reload failed"));
    expect(bits).toBe(18);
    await vi.waitFor(() => expect(reads()).toBeGreaterThan(before));
    await vi.waitFor(() => expect(autobanReads()).toBeGreaterThan(autobanBefore));
    await vi.waitFor(() => {
      expect(screen.client.getQueryState(["shield"])?.fetchStatus).toBe("idle");
      expect(screen.client.getQueryState(["shield-autoban"])?.fetchStatus).toBe("idle");
      expect(
        (screen.client.getQueryData(["shield"]) as { challenge: { bits: number } }).challenge.bits,
      ).toBe(18);
    });
    expect(sw.element().getAttribute("aria-checked")).toBe("true");
    expect((page.getByLabelText("Difficulty, bits").element() as HTMLInputElement).value).toBe(
      "18",
    );
    failFingerprints = false;
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() =>
      expect(page.getByRole("switch", { name: "TLS fingerprints" }).query()).toBeNull(),
    );
    expect(
      calls.filter((c) => c.method === "PUT" && c.path === "/api/v1/shield/challenge"),
    ).toHaveLength(1);
    expect(puts().map((c) => c.body)).toEqual([{ enabled: true }, { enabled: true }]);
  });

  it("keeps unsaved edits when another field changes on the server", async () => {
    serverAutoban = { ...autoban, enabled: true };
    await using screen = await render(<Harness />);
    await openSheet(screen);
    await userEvent.fill(page.getByLabelText("Blocked by rules"), "25");
    serverAutoban = { ...serverAutoban, limited: 40 };
    await screen.client.invalidateQueries({ queryKey: ["shield-autoban"] });
    await vi.waitFor(() =>
      expect((page.getByLabelText("Rate limited").element() as HTMLInputElement).value).toBe("40"),
    );
    expect((page.getByLabelText("Blocked by rules").element() as HTMLInputElement).value).toBe(
      "25",
    );
  });
});

it("asks for sudo to turn autoban on and keeps the draft when it is canceled", async () => {
  locked = true;
  let confirm = false;
  let asked = 0;
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    asked++;
    if (confirm) locked = false;
    queueMicrotask(() => sudoDone(confirm));
  });
  try {
    await using screen = await render(<Harness />);
    await openSheet(screen);
    const ban = page.getByRole("switch").first();
    await userEvent.click(ban);
    await expect.element(ban).toBeChecked();
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(asked).toBe(1));
    await expect.element(page.getByRole("button", { name: "Save" })).toBeEnabled();
    await expect.element(ban).toBeChecked();
    expect(serverAutoban.enabled).toBe(false);
    expect(puts()).toHaveLength(0);

    confirm = true;
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(serverAutoban.enabled).toBe(true));
    await vi.waitFor(() =>
      expect(page.getByRole("switch", { name: "TLS fingerprints" }).query()).toBeNull(),
    );
    expect(asked).toBe(2);
  } finally {
    stop();
  }
});

it("asks for sudo to switch TLS fingerprints", async () => {
  lockedFingerprints = true;
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    lockedFingerprints = false;
    queueMicrotask(() => sudoDone(true));
  });
  try {
    await using screen = await render(<Harness />);
    await openSheet(screen);
    await userEvent.click(page.getByRole("switch", { name: "TLS fingerprints" }));
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(fingerprints).toBe(true));
    await vi.waitFor(() =>
      expect(page.getByRole("switch", { name: "TLS fingerprints" }).query()).toBeNull(),
    );
    expect(puts().map((c) => c.body)).toEqual([{ enabled: true }, { enabled: true }]);
  } finally {
    stop();
  }
});

it("browser check settings say how a web app manifest passes the check", async () => {
  await using _ = await render(<ShieldSettingsSheet open />);
  await expect
    .element(page.getByText(/Browsers load a web app manifest without cookies/))
    .toBeVisible();
  await expect.element(page.getByText(/crossorigin="use-credentials"/)).toBeVisible();
});
