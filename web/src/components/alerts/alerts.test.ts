import { expect, test, vi } from "vite-plus/test";
import { i18n, t } from "@/i18n";
import { kindName } from "./alerts";
import { channelSummary } from "./channels";
import { kindDefaults, kindGroups, ruleTargets } from "./rules";
import type { AlertChannel } from "@/api/gen";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
  vi.stubGlobal("navigator", { language: "en" });
});

test("every alert kind has a name for the AI kind picker", () => {
  for (const locale of ["en", "ru"] as const) {
    void i18n.changeLanguage(locale);
    for (const kind of ["metric", ...Object.keys(kindDefaults)]) {
      const name = kindName(t, kind);
      expect(name, `${locale} ${kind}`).not.toContain("alerts.");
      expect(name.length).toBeGreaterThan(2);
    }
  }
  void i18n.changeLanguage("en");
});

test("every alert kind sits in exactly one picker group with a hint", () => {
  const grouped = kindGroups.flatMap(([, kinds]) => kinds);
  expect(grouped.toSorted()).toEqual(Object.keys(kindDefaults).toSorted());
  expect(new Set(grouped).size).toBe(grouped.length);
  for (const locale of ["en", "ru"] as const) {
    void i18n.changeLanguage(locale);
    for (const [group] of kindGroups)
      expect(t(`alerts.groups.${group}`), `${locale} ${group}`).not.toContain("alerts.");
    for (const kind of grouped)
      expect(t(`alerts.hints.${kind}`), `${locale} ${kind}`).not.toContain("alerts.");
  }
  void i18n.changeLanguage("en");
});

test("a webhook channel shows the host it posts to, never the path", () => {
  void i18n.changeLanguage("en");
  const base = {
    id: "c",
    name: "hook",
    enabled: true,
    has_secret: true,
    min_severity: "none" as const,
    rules: 0,
    created_at: "",
    updated_at: "",
  };
  expect(
    channelSummary({
      ...base,
      service: "generic",
      fields: { method: "PUT" },
      host: "hooks.example.com",
    }),
  ).toBe("Webhook · hooks.example.com");
});

test("rule targets match the server: listed channels plus enabled severity subscribers", () => {
  const ch = (id: string, min_severity: AlertChannel["min_severity"], enabled = true) =>
    ({ id, name: id, enabled, min_severity }) as AlertChannel;
  const chans = [
    ch("a", "none"),
    ch("b", "warning"),
    ch("c", "critical"),
    ch("d", "info", false),
    ch("e", "info"),
  ];
  const ids = (channels: string[], only: boolean, sev: string) =>
    ruleTargets({ channels, channels_only: only }, sev, chans)
      .map((x) => `${x.channel.id}${x.direct ? "!" : ""}`)
      .join(",");
  expect(ids([], false, "info")).toBe("e");
  expect(ids([], false, "warning")).toBe("b,e");
  expect(ids([], false, "critical")).toBe("b,c,e");
  expect(ids(["a"], false, "info")).toBe("a!,e");
  expect(ids(["e", "b"], false, "critical")).toBe("b!,c,e!");
  expect(ids(["d"], false, "critical")).toBe("b,c,d!,e");
  expect(ids([], true, "critical")).toBe("");
  expect(ids(["c", "a"], true, "info")).toBe("a!,c!");
});
