import { buildSpec } from "@/components/deploy/appForm";
import { describe, expect, it } from "vite-plus/test";
import type { App } from "@/api/gen";
import { envRows } from "./app";
import { changedPaths, draftView, initialForm, sectionOf } from "./editor";

function app(spec: object, kind: App["kind"] = "container"): App {
  return {
    id: "01960000-0000-7000-8000-000000000001",
    name: "shop",
    kind,
    status: "live",
    paused: false,
    updated_at: "2026-11-01T10:00:00Z",
    webhook_url: "",
    env: [],
    spec,
  } as unknown as App;
}

const shapes: Record<string, App> = {
  image: app({
    source: { trigger: "webhook" },
    build: { builder: "image", image: "traefik/whoami:v1.11.0" },
    run: { port: 80 },
  }),
  imageManual: app({ source: {}, build: { builder: "image", image: "nginx:1.29" }, run: {} }),
  git: app({
    source: { url: "https://github.com/a/b.git", trigger: "branch", branch: "main" },
    build: { builder: "railpack" },
    run: { port: 3000 },
  }),
  tag: app({
    source: { url: "git@x:a/b.git", trigger: "tag", branch: "v*" },
    build: { builder: "dockerfile" },
    run: { port: 3000, volumes: [{ name: "data", path: "/data" }] },
  }),
  static: app(
    {
      source: { url: "https://x/a.git", trigger: "manual", branch: "main" },
      build: { builder: "static", command: "npm run build" },
      run: { domain: "a.test", spa: true },
    },
    "static",
  ),
  compose: app(
    {
      source: { url: "https://x/a.git", branch: "main" },
      build: { builder: "compose", compose: "compose.yml" },
      run: {
        service: "web",
        port: 8080,
        routes: [{ path: "/api/", service: "api", port: 9000 }],
        external_volumes: ["ingrest-pg-main"],
        external_networks: ["proxy"],
      },
    },
    "compose",
  ),
  minimal: app({ source: {}, build: {}, run: {} }),
};

describe("app draft", () => {
  for (const [name, a] of Object.entries(shapes)) {
    it(`${name}: a saved draft reloads with no changes`, () => {
      const f = initialForm(a, ["docker"]);
      const view = draftView(f, envRows(a.env));
      const saved = { ...a, spec: buildSpec(f) };
      expect(
        changedPaths(draftView(initialForm(saved, ["docker"]), envRows(saved.env)), view),
      ).toEqual([]);
      expect(changedPaths(buildSpec(initialForm(saved, ["docker"])), saved.spec)).toEqual([]);
    });
  }

  it("sends the external lists back only as the server knows them", () => {
    const saved = (run: object) => {
      const a = shapes.compose!;
      const next = { ...a, spec: { ...a.spec, run: { service: "web", port: 8080, ...run } } };
      return JSON.parse(JSON.stringify(buildSpec(initialForm(next as typeof a, ["docker"])).run));
    };
    expect(saved({})).not.toHaveProperty("external_volumes");
    expect(saved({})).not.toHaveProperty("external_networks");
    const cleared = saved({ external_volumes: [], external_networks: [] });
    expect(cleared).toMatchObject({ external_volumes: [], external_networks: [] });
  });

  it("maps changed paths to the section that edits them", () => {
    expect(sectionOf("spec.source.branch", false)).toBe("triggers");
    expect(sectionOf("spec.source.trigger", true)).toBe("triggers");
    expect(sectionOf("spec.source.url", false)).toBe("source");
    expect(sectionOf("spec.build.image", true)).toBe("source");
    expect(sectionOf("spec.build.image", false)).toBe("build");
    expect(sectionOf("spec.run.external_volumes[1]", false)).toBe("build");
    expect(sectionOf("spec.run.host_access", false)).toBe("build");
    expect(sectionOf("spec.run.domain", false)).toBe("domain");
    expect(sectionOf("spec.run.volumes[0].path", false)).toBe("run");
    expect(sectionOf("spec.preview.days", false)).toBe("previews");
    expect(sectionOf("preview_password", false)).toBe("previews");
    expect(sectionOf("env[2].value", false)).toBe("variables");
    expect(sectionOf("token", false)).toBe("source");
  });

  it("lists changed leaves with array indexes", () => {
    expect(changedPaths({ a: [1, { b: 2 }] }, { a: [1, { b: 3 }, 4] })).toEqual(["a[1].b", "a[2]"]);
  });
});
