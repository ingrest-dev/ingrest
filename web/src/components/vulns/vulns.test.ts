import { expect, test } from "vite-plus/test";
import type { VulnResponse, VulnSourcesView } from "@/api/gen";
import { controls, sourcesBody } from "./vulns";

const view = {
  engine: "osv",
  check_minutes: 60,
  full_hours: 24,
  host: false,
  osv: true,
  osv_exclude: ["@company/*"],
  kev: true,
  epss: false,
  db_repositories: ["ghcr.io/aquasecurity/trivy-db:2"],
  db_check: {},
  osv_check: {},
  kev_check: {},
  setup: { free_disk_bytes: 1, memory_bytes: 1, engines: [] },
} as unknown as VulnSourcesView;

test("sourcesBody sends only the saved fields", () => {
  const body = sourcesBody(view);
  expect(Object.keys(body)).not.toContain("setup");
  expect(Object.keys(body)).not.toContain("db_check");
  expect(body.osv_exclude).toEqual(["@company/*"]);
  expect(body.engine).toBe("osv");
});

test("sourcesBody keeps lists when the server returned none", () => {
  const body = sourcesBody({
    ...view,
    osv_exclude: null,
    db_repositories: null,
  } as unknown as VulnSourcesView);
  expect(body.osv_exclude).toEqual([]);
  expect(body.db_repositories).toEqual([]);
});

test("sourcesBody keeps the scanner off", () => {
  expect(sourcesBody({ ...view, disabled: true } as VulnSourcesView).disabled).toBe(true);
  expect(sourcesBody(view).disabled).toBe(false);
});

test("a response left in force after the scanner went off can be restored", () => {
  expect(controls({ state: "kept", kind: "quarantine" } as VulnResponse)).toEqual(["restore"]);
});
