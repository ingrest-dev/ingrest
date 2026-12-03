import process from "node:process";
import console from "node:console";
import { existsSync, mkdirSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { execSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const web = join(dirname(fileURLToPath(import.meta.url)), "../..");
const out = process.argv[2] ?? join(web, "../docs.local/ui-audit");
const rules = {
  "stacked-overlays": "A dialog or sheet opened over another one (docs/ui.md, Sheets and dialogs)",
  "row-mix": "Controls in one row differ in height, font size or radius",
  "wrapped-label": "A button, tab, badge, header or short label wraps to a second line",
  "truncated-label": "A button, tab, badge or header label is cut off",
  "small-prose": "Text of 50+ characters below 14 px outside tables: prose must be text-sm",
  "tiny-text": "Text below 12 px",
  "small-control": "A form control lower than 32 px outside a table or list row",
  "xs-control": "A 24 px (xs) control outside a table or list row",
  "stretched-button": "A button much wider than its label",
  "button-icon": "An icon in a default button that is not 16 px",
  "row-gap": "A trailing button in a boxed row: the right gap differs from the vertical gap",
  "table-column-fonts": "One table column mixes text sizes",
  "table-row-fonts":
    "Values after the name differ in size within one row: tables keep them text-xs",
  "table-padding": "Header and first cell of a table start at different offsets",
  "duplicate-action": "Neighbouring buttons share a key word: possibly the same action twice",
  layout: "Generic layout checks from e2e/checks.ts (overflow, sideways scroll, broken text)",
  "dialog-should-be-sheet": "Dialog with more than 4 fields, sections or tabs",
  "nested-overlay": "An overlay rendered inside another overlay",
  "overlay-width-class": "Sheet width via className instead of size",
  "table-cell-padding": "Table cell with its own padding",
  "table-row-border": "Table row with its own border",
  "raw-color": "Tailwind palette colour instead of a token",
  "control-height-class": "Control height set by a class",
  "full-width-button": "Button w-full outside an auth or footer block",
};
const pageArea = {
  SiteEditPage: "sites",
  DeployAppPage: "deploy",
  JobPage: "jobs",
  JobsPage: "jobs",
  EventsPage: "container-events",
  WebServerPage: "webserver",
  DashboardPage: "dashboard",
  ApiReferencePage: "api-reference",
  CertificatesPage: "certificates",
  ProcessesPage: "processes",
};
const dirArea = { certs: "certificates", procs: "processes", api: "tokens" };
const kebab = (s) => s.replace(/([a-z])([A-Z])/g, "$1-$2").toLowerCase();
const areaOfFile = (file) => {
  const m = file.match(/web\/src\/pages\/(\w+)Page\.tsx$/);
  if (m) return pageArea[`${m[1]}Page`] ?? kebab(m[1]);
  const d = file.match(/web\/src\/components\/([a-z]+)\//);
  if (d) return dirArea[d[1]] ?? d[1];
  return "shared";
};
const areaOfRoute = (route) => route.slice(1).split("/")[0] || "dashboard";

const excluded = new Set(["/ui"]);
const grouped = new Map();
const samples = [];
const rawDir = join(out, "raw");
for (const project of existsSync(rawDir) ? readdirSync(rawDir) : [])
  for (const f of readdirSync(join(rawDir, project))) {
    const data = JSON.parse(readFileSync(join(rawDir, project, f), "utf8"));
    if (excluded.has(data.route)) continue;
    for (const i of data.issues) {
      const key = [project, i.rule, i.label, i.detail, i.where].join("|");
      const same = grouped.get(key);
      if (same) same.routes.add(data.route);
      else grouped.set(key, { ...i, route: data.route, project, routes: new Set([data.route]) });
    }
    for (const s of data.samples) samples.push({ ...s, route: data.route, project });
  }
const live = [...grouped.values()];
const statics = existsSync(join(out, "static.json"))
  ? JSON.parse(readFileSync(join(out, "static.json"), "utf8"))
  : [];

const areas = new Map();
const bucket = (a) => {
  if (!areas.has(a)) areas.set(a, { live: [], statics: [] });
  return areas.get(a);
};
for (const i of live) bucket(i.routes.size >= 3 ? "shared" : areaOfRoute(i.route)).live.push(i);
for (const s of statics) bucket(areaOfFile(s.file)).statics.push(s);

const esc = (s) =>
  String(s ?? "")
    .replace(/\|/g, "\\|")
    .replace(/\n/g, " ");
rmSync(join(out, "areas"), { recursive: true, force: true });
mkdirSync(join(out, "areas"), { recursive: true });
const summary = [];
for (const [area, { live: items, statics: st }] of [...areas].sort((a, b) =>
  a[0].localeCompare(b[0]),
)) {
  const lines = [`# ${area}`, ""];
  let n = 0;
  if (items.length) {
    lines.push("## Live", "");
    const byRule = Map.groupBy(items, (i) => i.rule);
    for (const [rule, list] of [...byRule].sort((a, b) => a[0].localeCompare(b[0]))) {
      lines.push(`### ${rule}`, "", `${rules[rule] ?? ""}`, "");
      for (const i of list.sort(
        (a, b) => a.project.localeCompare(b.project) || a.route.localeCompare(b.route),
      )) {
        n++;
        const pages =
          i.routes.size > 1
            ? `on ${i.routes.size} pages: ${[...i.routes].slice(0, 6).join(", ")}${i.routes.size > 6 ? ", …" : ""}`
            : i.route;
        const where = [pages, i.where, i.step].filter(Boolean).join(" · ");
        lines.push(
          `- [ ] **${area}-${n}** \`${i.project}\` "${esc(i.label)}" — ${esc(i.detail)}  `,
          `  ${esc(where)}${i.shot ? ` · [shot](../${i.shot})` : ""}`,
        );
      }
      lines.push("");
    }
  }
  if (st.length) {
    lines.push("## Code", "");
    const byRule = Map.groupBy(st, (s) => s.rule);
    for (const [rule, list] of [...byRule].sort((a, b) => a[0].localeCompare(b[0]))) {
      lines.push(`### ${rule}`, "", `${rules[rule] ?? ""}`, "");
      for (const s of list) {
        n++;
        lines.push(`- [ ] **${area}-${n}** \`${s.file}:${s.line}\` ${esc(s.detail)}`);
      }
      lines.push("");
    }
  }
  writeFileSync(join(out, "areas", `${area}.md`), lines.join("\n"));
  const count = (list, rule) => list.filter((x) => x.rule === rule).length;
  summary.push({
    area,
    live: items.length,
    code: st.length,
    top: [...new Set([...items, ...st].map((x) => x.rule))]
      .sort((a, b) => count([...items, ...st], b) - count([...items, ...st], a))
      .slice(0, 3),
  });
}

const outliers = [
  "# Outliers",
  "",
  "Values that are rare for their kind across all pages. The common value is the de facto standard; rare ones are candidates for a fix or a rule.",
  "",
];
for (const [kind, list] of [...Map.groupBy(samples, (s) => `${s.project} ${s.kind}`)].sort((a, b) =>
  a[0].localeCompare(b[0]),
)) {
  const byValue = Map.groupBy(list, (s) => s.value);
  if (byValue.size < 2) continue;
  const total = list.length;
  outliers.push(
    `## ${kind}`,
    "",
    [...byValue]
      .sort((a, b) => b[1].length - a[1].length)
      .map(([v, l]) => `\`${v}\` ×${l.length}`)
      .join(", "),
    "",
  );
  for (const [value, l] of byValue) {
    if (l.length / total > 0.15) continue;
    for (const s of l.slice(0, 8))
      outliers.push(
        `- \`${value}\` "${esc(s.label)}" — ${s.route} · ${esc(s.where)} · ${esc(s.step)}`,
      );
    if (l.length > 8) outliers.push(`- … ${l.length - 8} more`);
  }
  outliers.push("");
}
writeFileSync(join(out, "outliers.md"), outliers.join("\n"));

const ruleCount = Map.groupBy([...live, ...statics], (x) => x.rule);
const commit = execSync("git rev-parse --short HEAD", { cwd: web }).toString().trim();
const readme = [
  "# UI audit",
  "",
  `Commit ${commit}, ${new Date().toISOString().slice(0, 16).replace("T", " ")} UTC. Live: ${live.length} findings, code: ${statics.length}.`,
  "",
  "Run: `cd web && bunx playwright test -c playwright.audit.config.ts && node scripts/ui-audit/static.mjs && node scripts/ui-audit/report.mjs`.",
  "",
  "Live findings come from walking every page on the target (`.dev/audit.env`) at 1440 light en (`wide-en`) and 400 dark ru (`narrow-ru`), opening tabs, buttons, sheets and dialogs; nothing is submitted. Screenshots mark the element in magenta.",
  "",
  "## Rules",
  "",
  "| Rule | Count | Meaning |",
  "|---|---|---|",
  ...Object.entries(rules)
    .filter(([r]) => ruleCount.has(r))
    .sort((a, b) => ruleCount.get(b[0]).length - ruleCount.get(a[0]).length)
    .map(([r, m]) => `| ${r} | ${ruleCount.get(r).length} | ${m} |`),
  "",
  "## Areas",
  "",
  "| Area | Live | Code | Main rules |",
  "|---|---|---|---|",
  ...summary
    .sort((a, b) => b.live + b.code - a.live - a.code)
    .map(
      (s) => `| [${s.area}](areas/${s.area}.md) | ${s.live} | ${s.code} | ${s.top.join(", ")} |`,
    ),
  "",
  "See also [outliers.md](outliers.md): sizes that differ from the common value of their kind.",
  "",
];
writeFileSync(join(out, "README.md"), readme.join("\n"));
console.log(`live ${live.length}, code ${statics.length}, areas ${areas.size}`);
