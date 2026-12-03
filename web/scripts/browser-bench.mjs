import { spawn } from "node:child_process";
import { Buffer } from "node:buffer";
import console from "node:console";
import { createHash } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readFileSync,
  readdirSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { homedir, tmpdir } from "node:os";
import { dirname, join } from "node:path";
import process, { loadEnvFile } from "node:process";
import { performance } from "node:perf_hooks";
import { setTimeout as sleep } from "node:timers/promises";
import { chromium } from "@playwright/test";
import { findProblems } from "../e2e/checks.ts";

const lightpanda = {
  version: "1.0.2",
  sha256: "ae7d01d261efb9e480e18ce3424533332883863bcf70b12a4321b5733f37e19e",
  path: ".e2e/lightpanda/lightpanda",
};

async function fetchLightpanda() {
  if (existsSync(lightpanda.path)) return;
  const url = `https://github.com/lightpanda-io/browser/releases/download/${lightpanda.version}/lightpanda-x86_64-linux`;
  const response = await globalThis.fetch(url);
  if (!response.ok) throw new Error(`${url}: ${response.status}`);
  const body = Buffer.from(await response.arrayBuffer());
  if (createHash("sha256").update(body).digest("hex") !== lightpanda.sha256)
    throw new Error("lightpanda checksum mismatch");
  mkdirSync(dirname(lightpanda.path), { recursive: true });
  writeFileSync(lightpanda.path, body, { mode: 0o755 });
}

const envFile = "../.dev/e2e.env";
if (existsSync(envFile)) loadEnvFile(envFile);

const rounds = Number(process.env.BENCH_ROUNDS ?? 3);
const only = process.env.BENCH_ONLY;
const port = 9333;
const tick = 100;
const clockHz = 100;
const timeout = 15_000;

const withText = (path, text) => async (page, base) => {
  await page.goto(base + path, { timeout });
  await page.getByText(text).first().waitFor({ timeout });
};

const withRows = (path) => async (page, base) => {
  await page.goto(base + path, { timeout });
  await page.locator("tbody tr").first().waitFor({ timeout });
  if ((await page.locator("tbody tr").count()) < 2) throw new Error("table has no data");
};

const scenarios = [
  {
    name: "dashboard",
    run: async (page, base) => {
      await page.goto(`${base}/`, { timeout });
      await page.getByRole("link", { name: "Sites" }).first().waitFor({ timeout });
      await page.waitForFunction(
        () => globalThis.document.querySelector("main")?.textContent.length > 200,
        null,
        {
          timeout,
        },
      );
    },
  },
  { name: "sites", run: withText("/sites", "demo-docker") },
  { name: "containers", run: withText("/containers", "ingrest-edge") },
  { name: "images", run: withText("/images", "ingrest-app/demo-docker") },
  { name: "cron", run: withRows("/cron") },
  { name: "jobs", run: withRows("/jobs") },
  {
    name: "add-site-dialog",
    run: async (page, base) => {
      await page.goto(`${base}/sites`, { timeout });
      await page.getByRole("button", { name: "Add site" }).first().click({ timeout });
      await page.locator("#w-domain").waitFor({ timeout });
      await page.locator("#w-domain").fill("bench.test.lan");
      if ((await page.locator("#w-domain").inputValue()) !== "bench.test.lan")
        throw new Error("input keeps no value");
    },
  },
  {
    name: "layout-checks",
    run: async (page, base) => {
      await page.goto(`${base}/sites`, { timeout });
      await page.getByText("demo-docker").first().waitFor({ timeout });
      const box = await page.evaluate(() => {
        const main = globalThis.document.querySelector("main").getBoundingClientRect();
        const row = globalThis.document.querySelector("tbody tr")?.getBoundingClientRect();
        return {
          main: Math.round(main.width),
          row: Math.round(row?.height ?? 0),
          font: globalThis.getComputedStyle(globalThis.document.querySelector("tbody td")).fontSize,
          width: globalThis.document.documentElement.scrollWidth,
        };
      });
      if (box.main < 900 || box.main > 1440 || box.row < 20 || box.font !== "13px")
        throw new Error(`no real layout: ${JSON.stringify(box)}`);
      const problems = await page.evaluate(findProblems);
      if (problems.length) throw new Error(`findProblems: ${problems.slice(0, 2).join("; ")}`);
    },
  },
  {
    name: "screenshot",
    run: async (page, base) => {
      await page.goto(`${base}/sites`, { timeout });
      await page.getByText("demo-docker").first().waitFor({ timeout });
      const shot = await page.screenshot({ timeout });
      if (shot.length < 80_000) throw new Error(`unstyled screenshot: ${shot.length} bytes`);
    },
  },
];

function tree(root) {
  const parents = new Map();
  for (const entry of readdirSync("/proc")) {
    if (!/^\d+$/.test(entry)) continue;
    try {
      const stat = readFileSync(`/proc/${entry}/stat`, "utf8");
      parents.set(Number(entry), Number(stat.slice(stat.lastIndexOf(")") + 2).split(" ")[1]));
    } catch {
      continue;
    }
  }
  const found = new Set([root]);
  for (let grown = true; grown;) {
    grown = false;
    for (const [pid, parent] of parents) {
      if (found.has(parent) && !found.has(pid)) {
        found.add(pid);
        grown = true;
      }
    }
  }
  return [...found];
}

function pssBytes(pid) {
  try {
    const match = readFileSync(`/proc/${pid}/smaps_rollup`, "utf8").match(/^Pss:\s+(\d+) kB/m);
    return match ? Number(match[1]) * 1024 : 0;
  } catch {
    return 0;
  }
}

function cpuSeconds(pid) {
  try {
    const stat = readFileSync(`/proc/${pid}/stat`, "utf8");
    const fields = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
    return (Number(fields[11]) + Number(fields[12])) / clockHz;
  } catch {
    return 0;
  }
}

function watch(root) {
  const seen = new Map();
  const sample = { peak: 0, last: 0, stop: false };
  const loop = (async () => {
    while (!sample.stop) {
      const pids = tree(root);
      let total = 0;
      for (const pid of pids) {
        total += pssBytes(pid);
        const cpu = cpuSeconds(pid);
        if (cpu > 0) seen.set(pid, cpu);
      }
      sample.last = total;
      sample.peak = Math.max(sample.peak, total);
      await sleep(tick);
    }
  })();
  return {
    sample,
    cpu: () => [...seen.values()].reduce((a, b) => a + b, 0),
    stop: async () => {
      sample.stop = true;
      await loop;
    },
  };
}

async function waitPort() {
  for (let i = 0; i < 100; i++) {
    try {
      const response = await globalThis.fetch(`http://127.0.0.1:${port}/json/version`);
      if (response.ok) return (await response.json()).webSocketDebuggerUrl;
    } catch {
      await sleep(100);
    }
  }
  throw new Error("browser did not open its CDP port");
}

function shellPath() {
  const root = join(homedir(), ".cache/ms-playwright");
  const dir = readdirSync(root).findLast((name) => name.startsWith("chromium_headless_shell-"));
  if (!dir) throw new Error("run bun run e2e:browser first");
  return join(root, dir, "chrome-headless-shell-linux64/chrome-headless-shell");
}

const chromiumEngine =
  (binary, ...flags) =>
  () => {
    const dir = mkdtempSync(join(tmpdir(), "bench-chrome-"));
    const child = spawn(
      binary,
      [
        ...flags,
        `--remote-debugging-port=${port}`,
        `--user-data-dir=${dir}`,
        "--ignore-certificate-errors",
        "--no-first-run",
        "--no-default-browser-check",
        "--disable-background-networking",
        "--disable-component-update",
        "--disable-sync",
        "--metrics-recording-only",
        "--window-size=1440,900",
      ],
      { stdio: "ignore" },
    );
    return { child, cleanup: () => rmSync(dir, { recursive: true, force: true }) };
  };

const engines = {
  chrome: chromiumEngine("/usr/bin/google-chrome", "--headless=new"),
  shell: chromiumEngine(shellPath()),
  lightpanda: () => {
    const cache = mkdtempSync(join(tmpdir(), "bench-lightpanda-"));
    const child = spawn(
      lightpanda.path,
      [
        "serve",
        "--host",
        "127.0.0.1",
        "--port",
        String(port),
        "--insecure-disable-tls-host-verification",
        "--load-resources",
        "stylesheet",
        "--http-cache-dir",
        cache,
        "--log-level",
        "error",
      ],
      {
        stdio: ["ignore", "ignore", process.env.BENCH_LOG ? "inherit" : "ignore"],
        env: { ...process.env, LIGHTPANDA_DISABLE_TELEMETRY: "true" },
      },
    );
    return { child, cleanup: () => rmSync(cache, { recursive: true, force: true }) };
  },
};

async function login(context, base) {
  const page = await context.newPage();
  await page.goto(base + process.env.INGREST_ENTRY, { timeout });
  await page.getByRole("textbox", { name: "Username" }).fill(process.env.INGREST_USER);
  await page.getByRole("textbox", { name: "Password" }).fill(process.env.INGREST_PASSWORD);
  await page.getByRole("button", { name: "Sign in" }).click();
  await page.waitForURL((url) => url.pathname !== "/login", { timeout });
  return page;
}

async function round(engine, base) {
  const started = Date.now();
  const { child, cleanup } = engines[engine]();
  const watcher = watch(child.pid);
  const out = { engine, steps: {}, errors: {} };
  let browser;
  try {
    const ws = await waitPort();
    out.startMs = Date.now() - started;
    browser = await chromium.connectOverCDP(ws, { timeout });
    const context = await browser.newContext({
      ignoreHTTPSErrors: true,
      viewport: { width: 1440, height: 900 },
      locale: "en-US",
    });
    let page;
    const loginStart = performance.now();
    try {
      page = await login(context, base);
      out.steps.login = performance.now() - loginStart;
    } catch (error) {
      out.errors.login = String(error.message).split("\n")[0];
      return out;
    }
    for (const s of scenarios) {
      if (only && !only.split(",").includes(s.name)) continue;
      const begin = performance.now();
      try {
        await s.run(page, base);
        out.steps[s.name] = performance.now() - begin;
      } catch (error) {
        out.errors[s.name] = String(error.message).split("\n")[0];
      }
    }
    return out;
  } finally {
    out.totalMs = Date.now() - started;
    await browser?.close().catch(() => {});
    await sleep(tick * 2);
    out.cpuS = watcher.cpu();
    out.peakMb = watcher.sample.peak / 1024 / 1024;
    await watcher.stop();
    child.kill("SIGKILL");
    for (const pid of tree(child.pid)) {
      try {
        process.kill(pid, "SIGKILL");
      } catch {
        continue;
      }
    }
    await sleep(300);
    cleanup();
  }
}

const median = (list) => {
  const sorted = [...list].sort((a, b) => a - b);
  return sorted[Math.floor(sorted.length / 2)];
};

await fetchLightpanda();
const results = [];
for (const engine of (process.env.BENCH_ENGINES ?? "chrome,lightpanda").split(",")) {
  for (let i = 0; i < rounds; i++) {
    const r = await round(engine, process.env.INGREST_URL);
    results.push(r);
    console.log(
      engine,
      `round ${i + 1}: total ${r.totalMs} ms, cpu ${r.cpuS?.toFixed(2)} s, peak PSS ${r.peakMb?.toFixed(0)} MB, passed ${Object.keys(r.steps).length}, failed ${Object.keys(r.errors).length}`,
    );
    for (const [name, message] of Object.entries(r.errors)) console.log("  fail", name, message);
    await sleep(1000);
  }
}

writeFileSync(".e2e/browser-bench.json", JSON.stringify(results, null, 2));

for (const engine of new Set(results.map((r) => r.engine))) {
  const list = results.filter((r) => r.engine === engine);
  const names = [...new Set(list.flatMap((r) => Object.keys(r.steps)))];
  console.log(`\n${engine}: median of ${list.length} rounds`);
  console.log(
    `  total ${median(list.map((r) => r.totalMs))} ms, cpu ${median(list.map((r) => r.cpuS)).toFixed(2)} s, peak PSS ${median(list.map((r) => r.peakMb)).toFixed(0)} MB`,
  );
  for (const name of names) {
    const times = list.map((r) => r.steps[name]).filter((v) => v !== undefined);
    console.log(`  ${name}: ${median(times).toFixed(0)} ms (${times.length}/${list.length})`);
  }
}
