import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { Site, SiteHints, SiteRecommendation } from "@/api/gen";
import { render } from "../../../test/render";
import { draftOf, SiteEditorProvider, type SiteDraft } from "./editor";
import SiteRecommendations from "./SiteRecommendations";

const site = {
  id: "s1",
  node_id: "local",
  name: "web",
  type: "static",
  enabled: true,
  spec: { domains: ["web.test"], tls: { certificate: "c1" } },
  created_at: "2026-11-01T00:00:00Z",
  updated_at: "2026-11-01T00:00:00Z",
} as unknown as Site;

const all: SiteRecommendation[] = [
  {
    key: "compression",
    severity: "warn",
    section: "performance",
    fix: "compression",
    numbers: { requests: 400, bytes: 16 << 20, saved: 11 << 20 },
  },
  { key: "http1", severity: "info", numbers: { requests: 5000, share: 40 } },
  {
    key: "shield_probes",
    severity: "warn",
    section: "security",
    fix: "shield_preset",
    preset: "generic",
    paths: ["/.env", "/.git/config"],
    numbers: { requests: 300 },
  },
  {
    key: "images",
    severity: "info",
    paths: ["/hero.jpg"],
    numbers: { requests: 900, bytes: 200 << 20 },
  },
];

let hidden: Set<string>;
let unchecked: SiteHints["unchecked"];
let reads = 0;
let scans: number;
const writes: { method: string; path: string; body: unknown }[] = [];

function hints(): SiteHints {
  return {
    items: all.filter((r) => !hidden.has(r.key)),
    hidden: all.filter((r) => hidden.has(r.key)),
    window: {
      from: "2026-10-30T12:00:00Z",
      to: "2026-11-06T11:00:00Z",
      requests: 12000,
      partial: false,
    },
    scanned_at: "2026-11-06T12:00:00Z",
    enough: true,
    unchecked,
  };
}

beforeEach(() => {
  hidden = new Set(["images"]);
  unchecked = undefined;
  scans = 0;
  reads = 0;
  writes.length = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const json = (v: unknown) =>
      new Response(JSON.stringify(v), { headers: { "Content-Type": "application/json" } });
    if (input.method === "GET" && url.pathname.endsWith("/sites/s1/recommendations")) {
      if (url.searchParams.get("refresh") === "true") scans++;
      else reads++;
      return json(hints());
    }
    if (input.method === "GET" && url.pathname.endsWith("/shield")) {
      return json({
        rules: [
          {
            id: "r1",
            name: "Secret scanners",
            action: "block",
            conditions: [],
            managed: "generic/secrets",
            sites: ["s9"],
          },
        ],
        sites: [],
        presets: [],
      });
    }
    const body = await input.json().catch(() => null);
    writes.push({ method: input.method, path: url.pathname.replace(/^.*\/api\/v1/, ""), body });
    const m = url.pathname.match(/recommendations\/(\w+)\/hidden$/);
    if (m) {
      if ((body as { hidden: boolean }).hidden) hidden.add(m[1]);
      else hidden.delete(m[1]);
      return new Response(null, { status: 204 });
    }
    return json({ dry_run: false });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function Harness({ onState }: { onState: (d: SiteDraft, section: string) => void }) {
  const [draft, setDraft] = useState<SiteDraft>(() => draftOf(site));
  const [section, setSection] = useState("recommendations");
  onState(draft, section);
  return (
    <SiteEditorProvider
      value={{
        site,
        draft,
        setDraft,
        errors: {},
        certs: [],
        busy: false,
        confDirty: false,
        setConfDirty: () => {},
        remove: () => {},
        go: setSection,
      }}
    >
      <output>{section}</output>
      <SiteRecommendations />
    </SiteEditorProvider>
  );
}

function rows(root: HTMLElement) {
  return [...root.querySelectorAll("[data-recommendation]")].map((e) =>
    e.getAttribute("data-recommendation"),
  );
}

describe("SiteRecommendations", () => {
  it("says which asset checks a site without static logs skips", async () => {
    const note =
      /Asset and cache checks \(ready copies, browser cache, images, proxy cache hits\) are skipped/;
    {
      await using screen = await render(<Harness onState={() => {}} />);
      await expect.element(screen.getByText("Turn on compression")).toBeVisible();
      await expect.element(screen.getByText(note)).not.toBeInTheDocument();
    }
    unchecked = ["ready_copies", "asset_cache", "images", "cache_low"];
    await using screen = await render(<Harness onState={() => {}} />);
    await expect.element(screen.getByText(note)).toBeVisible();
  });

  it("applies, hides, restores and turns on a preset", async () => {
    let draft = draftOf(site);
    let section = "";
    await using screen = await render(
      <Harness
        onState={(d, s) => {
          draft = d;
          section = s;
        }}
      />,
    );
    const row = (key: string) => screen.container.querySelector(`[data-recommendation="${key}"]`)!;
    await expect.element(screen.getByText("Turn on compression")).toBeVisible();
    expect(rows(screen.container)).toEqual(["compression", "http1", "shield_probes"]);
    await expect.element(screen.getByText("/.git/config")).toBeVisible();
    await expect.element(screen.getByText("Turn on the Generic Shield preset")).toBeVisible();

    await userEvent.click(row("compression").querySelector("button")!);
    expect(draft.spec.compression).toBe(true);
    expect(section).toBe("performance");
    expect(writes).toEqual([]);
    await expect.element(screen.getByRole("button", { name: "In the draft" })).toBeVisible();

    await userEvent.click(row("http1").querySelector("button[aria-label='Hide']")!);
    await expect.poll(() => rows(screen.container)).toEqual(["compression", "shield_probes"]);
    expect(writes.at(-1)).toEqual({
      method: "PUT",
      path: "/sites/s1/recommendations/http1/hidden",
      body: { hidden: true },
    });
    expect(draft.spec.compression).toBe(true);

    await userEvent.click(screen.getByText("Show hidden (2)"));
    expect(rows(screen.container)).toEqual(["compression", "shield_probes", "http1", "images"]);
    await userEvent.click(row("images").querySelector("button")!);
    await expect
      .poll(() => rows(screen.container))
      .toEqual(["compression", "shield_probes", "images", "http1"]);
    expect(writes.at(-1)).toEqual({
      method: "PUT",
      path: "/sites/s1/recommendations/images/hidden",
      body: { hidden: false },
    });

    const before = reads;
    await userEvent.click(row("shield_probes").querySelector("button")!);
    await userEvent.click(page.getByRole("button", { name: "Turn on", exact: true }));
    await expect.poll(() => writes.some((w) => w.path === "/shield/presets/generic")).toBe(true);
    expect(writes.find((w) => w.path === "/shield/presets/generic")).toEqual({
      method: "PUT",
      path: "/shield/presets/generic",
      body: { enabled: true, sites: ["s1", "s9"] },
    });
    await expect.poll(() => reads).toBeGreaterThan(before);
    expect(scans).toBe(0);
    expect(draft.spec.compression).toBe(true);
    expect(section).toBe("performance");
  });

  it("leaves out advice of an older node this panel no longer gives", async () => {
    const old = [
      { key: "http3", severity: "info", section: "tls", fix: "http3", numbers: { requests: 5000 } },
    ] as unknown as SiteRecommendation[];
    const saved = all.splice(0, all.length, ...old);
    hidden = new Set();
    {
      await using screen = await render(<Harness onState={() => {}} />);
      await expect.element(screen.getByText("Nothing to recommend")).toBeVisible();
      expect(rows(screen.container)).toEqual([]);
    }
    all.push(...saved);
    hidden = new Set(["http3", "images"]);
    await using screen = await render(<Harness onState={() => {}} />);
    await userEvent.click(screen.getByText("Show hidden (1)"));
    expect(rows(screen.container)).toEqual(["compression", "http1", "shield_probes", "images"]);
    all.splice(0, all.length, ...saved);
  });

  it("explains advice without a fix", async () => {
    all.splice(
      0,
      all.length,
      {
        key: "asset_cache",
        severity: "info",
        section: "performance",
        paths: ["/assets/app-3f9a2b7c.js"],
        numbers: { requests: 300, share: 100, unhashed: 12 },
      },
      {
        key: "shield_probes",
        severity: "warn",
        section: "security",
        preset: "generic",
        paths: ["/.env"],
        numbers: { requests: 300, preset_custom: 1 },
      },
    );
    hidden = new Set();
    await using screen = await render(<Harness onState={() => {}} />);
    await expect.element(screen.getByText(/without a hash in the name: 12/)).toBeVisible();
    await expect.element(screen.getByText(/has its own settings on other sites/)).toBeVisible();
    expect(screen.container.querySelectorAll("[data-recommendation] button")).toHaveLength(4);
    expect(
      [...screen.container.querySelectorAll("[data-recommendation] button")].map(
        (b) => b.textContent,
      ),
    ).toEqual(["Open", "", "Open", ""]);
  });
});
