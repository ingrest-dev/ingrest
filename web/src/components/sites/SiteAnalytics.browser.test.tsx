import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { useState } from "react";
import type { Site } from "@/api/gen";
import { render } from "../../../test/render";
import { draftOf, SiteEditorProvider } from "./editor";
import SiteAnalytics from "./SiteAnalytics";

const site = {
  id: "s1",
  node_id: "local",
  name: "web",
  type: "static",
  enabled: true,
  spec: { domains: ["web.test"] },
  created_at: "2026-11-01T00:00:00Z",
  updated_at: "2026-11-01T00:00:00Z",
} as unknown as Site;

const totals = {
  requests: 120,
  visitors: 9,
  blocked: 4,
  bots: 20,
  humans: 100,
  bytes: 4096,
  s4xx: 6,
  s5xx: 1,
};
const JA4 = "t13d1516h2_8daaf6152771_02713d6af862";

function tops(range: string) {
  const fp = fingerprinted.has(range);
  return {
    tops: {
      paths: [
        ...Array.from({ length: 8 }, (_, i) => ({ key: `/p${i}`, count: 20 - i * 2 })),
        { key: "(other)", count: 6 },
      ],
      referrers:
        range === "30d"
          ? []
          : [
              { key: "google.com", count: 30 },
              { key: "t.me", count: 10 },
            ],
      countries: [{ key: "DE", count: 50 }],
      browsers: [{ key: "Chrome", count: 100 }],
      bots: fp ? [{ key: "Spoofed browser", count: 3 }] : [],
      tls: fp
        ? [
            { key: "chromium", count: 40 },
            { key: "openssl", count: 5 },
            { key: "(unknown)", count: 2 },
          ]
        : [],
      ja4: fp ? [{ key: JA4, count: 40 }] : [],
    },
    top_totals: {
      paths: 120,
      referrers: range === "30d" ? 0 : 40,
      countries: 60,
      browsers: 100,
      bots: fp ? 3 : 0,
      tls: fp ? 47 : 0,
      ja4: fp ? 40 : 0,
    },
  };
}
const ranges: string[] = [];
const fingerprinted = new Set<string>();

beforeEach(() => {
  ranges.length = 0;
  fingerprinted.clear();
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const range = url.searchParams.get("range") ?? "7d";
    ranges.push(range);
    const body = url.pathname.endsWith("/analytics")
      ? {
          site: "s1",
          range,
          from: "2026-11-05T00:00:00Z",
          to: "2026-11-12T00:00:00Z",
          step: 3600,
          totals,
          previous: totals,
          series: [{ t: "2026-11-11T00:00:00Z", ...totals }],
          ...tops(range),
        }
      : {};
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
});
afterEach(() => vi.unstubAllGlobals());

function Host() {
  const [draft, setDraft] = useState(draftOf(site));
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
        go: () => {},
      }}
    >
      <SiteAnalytics />
    </SiteEditorProvider>
  );
}

async function legendIsSmall() {
  const names = ["2xx/3xx", "4xx", "5xx", "Shield"];
  const items = await vi.waitFor(() => {
    const found = names.map((n) =>
      [...document.querySelectorAll<HTMLElement>("span")].find(
        (el) => el.textContent?.trim() === n && el.querySelector("span"),
      ),
    );
    expect(found.every(Boolean)).toBe(true);
    return found as HTMLElement[];
  });
  const muted = getComputedStyle(document.querySelector("p.text-muted-foreground")!).color;
  for (const item of items) {
    const style = getComputedStyle(item);
    expect({ text: item.textContent, size: style.fontSize, color: style.color }).toEqual({
      text: item.textContent,
      size: "12px",
      color: muted,
    });
  }
}

it("keeps the request legend at muted text-xs on every range", async () => {
  await using screen = await render(<Host />);
  await legendIsSmall();
  for (const label of ["24 h", "30 days", "90 days", "7 days"]) {
    await screen.getByText(label, { exact: true }).click();
    await expect
      .poll(() => ranges.at(-1))
      .toBe({ "24 h": "24h", "30 days": "30d", "90 days": "90d", "7 days": "7d" }[label]);
    await legendIsSmall();
  }
  await expect.element(page.getByText("Shield", { exact: true })).toBeVisible();
});

function section(title: string) {
  const h = [...document.querySelectorAll("h3")].find((el) => el.textContent === title);
  expect(h, title).toBeTruthy();
  return h!.closest("section")!;
}

function rowsOf(el: Element) {
  return [...el.querySelectorAll(".grid-cols-\\[minmax\\(0\\,1fr\\)_auto_auto\\]")].map((r) =>
    [...r.children].slice(1).map((c) => c.textContent),
  );
}

async function breakdownHolds(range: string) {
  await vi.waitFor(() => {
    const who = Object.fromEntries(
      [...document.querySelectorAll<HTMLElement>("[data-who]")].map((el) => [
        el.dataset.who,
        el.textContent,
      ]),
    );
    expect(who).toEqual({
      humans: "People10083%",
      bots: "Bots1613%",
      blocked: "Shield blocks43.3%",
    });
    const paths = section("What they request");
    expect(rowsOf(paths)).toEqual([
      ["/p0", "17%", "20"],
      ["/p1", "15%", "18"],
      ["/p2", "13%", "16"],
      ["/p3", "12%", "14"],
      ["/p4", "10%", "12"],
      ["/p5", "8.3%", "10"],
      ["Others", "25%", "30"],
    ]);
    const sources = paths.textContent ?? "";
    if (range === "30d") {
      expect(sources).toContain("every visit was direct");
      expect(paths.querySelectorAll("[data-slot=badge]").length).toBe(0);
    } else {
      expect([...paths.querySelectorAll("[data-slot=badge]")].map((b) => b.textContent)).toEqual([
        "google.com75%",
        "t.me25%",
      ]);
    }
    const audience = section("Who visits").textContent ?? "";
    expect(audience).toContain("GermanyDE50");
    expect(audience).toContain("Others10");
    const connect = section("How they connect");
    if (fingerprinted.has(range)) {
      expect(connect.textContent).not.toContain("No TLS connections");
      for (const label of ["Chromium 85%", "OpenSSL 11%", "Unknown stack 4.3%"]) {
        expect(connect.textContent).toContain(label);
      }
      expect(audience).toContain("Spoofed browser");
      const fp = [...connect.querySelectorAll("span")].find((el) => el.textContent === JA4);
      expect(fp?.className).toContain("font-mono");
    } else {
      expect(connect.textContent).toContain("No TLS connections in the period.");
      expect(connect.textContent).not.toContain(JA4);
      expect(audience).toContain("No bots.");
    }
  });
}

it("keeps breakdown shares consistent on every range", async () => {
  fingerprinted.add("24h");
  await using screen = await render(<Host />);
  await breakdownHolds("7d");
  for (const [label, range] of [
    ["24 h", "24h"],
    ["30 days", "30d"],
    ["90 days", "90d"],
    ["24 h", "24h"],
    ["7 days", "7d"],
  ] as const) {
    await screen.getByText(label, { exact: true }).click();
    await expect.poll(() => ranges.at(-1)).toBe(range);
    await breakdownHolds(range);
  }
});

it("copies a JA4 fingerprint by clicking it", async () => {
  fingerprinted.add("7d");
  const copied: string[] = [];
  vi.spyOn(navigator.clipboard, "writeText").mockImplementation(async (text) => {
    copied.push(text);
  });
  await using screen = await render(<Host />);
  await screen.getByText(JA4, { exact: true }).click();
  await expect.poll(() => copied).toEqual([JA4]);
});
