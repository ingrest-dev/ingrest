import { describe, expect, it } from "vite-plus/test";
import { pages as routes } from "@/routes";
import { itemActive, navGroups, navPages, sectionTabs } from "./nav";

const items = navGroups.flatMap((g) => g.items);

describe("nav", () => {
  it("keeps the sidebar short", () => {
    expect(items.map((i) => i.to)).toEqual([
      "/",
      "/sites",
      "/shield",
      "/firewall",
      "/deploy",
      "/containers",
      "/database",
      "/backups",
      "/metrics",
      "/logs",
      "/alerts",
      "/files",
      "/terminal",
      "/cron",
      "/updates",
      "/settings",
    ]);
  });

  it("reaches every page from the palette", () => {
    const paths = routes.map((r) => r.path).filter((p) => p !== "/" && !p.includes("$"));
    const hidden = ["/setup", "/login", "/ui"];
    const pages = navPages().map((p) => p.to);
    expect(paths.filter((p) => !hidden.includes(p) && !pages.includes(p))).toEqual([]);
  });

  it("shows section tabs on listed pages only", () => {
    expect(sectionTabs("/outbound")?.map((t) => t.to)).toEqual(["/firewall", "/outbound", "/dns"]);
    expect(sectionTabs("/dns")?.map((t) => t.to)).toEqual(["/firewall", "/outbound", "/dns"]);
    expect(sectionTabs("/jobs")?.map((t) => t.to)).toEqual(["/logs", "/audit", "/jobs"]);
    expect(sectionTabs("/jobs/0190")).toBeUndefined();
    expect(sectionTabs("/mesh")?.map((t) => t.to)).toEqual(["/nodes", "/mesh"]);
    expect(sectionTabs("/sites/0190")).toBeUndefined();
    expect(sectionTabs("/deploy/0190")).toBeUndefined();
    expect(sectionTabs("/settings")).toBeUndefined();
  });

  it.each([
    ["/outbound", "/firewall"],
    ["/dns", "/firewall"],
    ["/vulns", "/shield"],
    ["/library", "/deploy"],
    ["/deploy/0190", "/deploy"],
    ["/certificates", "/sites"],
    ["/webserver", "/sites"],
    ["/settings", "/settings"],
    ["/audit", "/logs"],
    ["/jobs", "/logs"],
    ["/jobs/0190", "/logs"],
  ])("lights the entry of %s", (path, to) => {
    expect(items.filter((i) => itemActive(path, i)).map((i) => i.to)).toEqual([to]);
  });

  it.each(["/tokens", "/api-reference", "/nodes"])(
    "lights nothing on %s from shell menus",
    (path) => {
      expect(items.filter((i) => itemActive(path, i))).toEqual([]);
    },
  );
});
