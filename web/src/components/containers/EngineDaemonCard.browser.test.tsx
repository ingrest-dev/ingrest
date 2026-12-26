import { afterEach, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import type { EngineConfig } from "@/api/gen";
import { render } from "../../../test/render";
import EngineDaemonCard from "./EngineDaemonCard";
import EngineDaemons from "./EngineDaemons";

afterEach(async () => {
  vi.unstubAllGlobals();
  await page.viewport(1440, 900);
});

const config: EngineConfig = {
  kind: "docker",
  installed: true,
  extra: [],
  files: ["/etc/docker/daemon.json"],
  layout: {
    socket: "/var/run/docker.sock",
    config_file: "/etc/docker/daemon.json",
    source: "default",
  },
  settings: {
    address_pools: [],
    dns: [],
    registry_mirrors: [],
    log_max_size: "10m",
    log_max_file: 3,
  },
};

const limits = () => {
  const row = document.querySelector("[data-slot=log-limits]")!;
  const lists = [...row.querySelectorAll<HTMLElement>("[role=tablist]")];
  return {
    clipped: lists.filter((l) => l.scrollWidth > l.clientWidth + 1).length,
    oneRow: new Set(lists.map((l) => Math.round(l.getBoundingClientRect().top))).size === 1,
  };
};

it.each([
  [760, true],
  [520, false],
])("log limits fit a %ipx settings column, one row: %s", async (width, oneRow) => {
  await using screen = await render(
    <div style={{ width }}>
      <EngineDaemonCard config={config} />
    </div>,
  );
  await expect.element(screen.getByText("10 MB")).toBeVisible();
  await expect.poll(limits).toEqual({ clipped: 0, oneRow });
});

it("shows a running Docker restart and refuses another one until it ends", async () => {
  const card = (patch: Partial<EngineConfig>) => (
    <EngineDaemonCard config={{ ...config, ...patch }} />
  );
  await using screen = await render(card({ restart_required: true }));
  const restart = screen.getByRole("button", { name: "Restart now" });
  await expect.element(restart).toBeEnabled();

  await screen.rerender(card({ restart_required: true, restarting: true }));
  await expect.element(screen.getByText("Docker is restarting")).toBeVisible();
  await expect.element(restart).not.toBeInTheDocument();
  expect(document.querySelector("[data-slot=log-limits]")!.closest("[inert]")).not.toBeNull();
  await expect.element(screen.getByRole("button", { name: "Save and restart" })).toBeDisabled();
  await expect.element(screen.getByRole("button", { name: "Save", exact: true })).toBeDisabled();

  await screen.rerender(card({ restarting: false }));
  await expect.element(screen.getByText("Docker is restarting")).not.toBeInTheDocument();
});

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": status < 400 ? "application/json" : "application/problem+json" },
  });

function daemon() {
  const state = { config, sent: [] as unknown[] };
  vi.stubGlobal("fetch", async (input: Request) => {
    if (input.method === "PUT") {
      state.sent.push(await input.json());
      state.config = { ...config, restarting: true, job_id: "job-1" };
      return json({ config: state.config, changed: ["dns"], job_id: "job-1" });
    }
    return json({ items: [state.config] });
  });
  return state;
}

const dns = () => page.getByPlaceholder("1.1.1.1, 9.9.9.9");
const mirrors = () => page.getByPlaceholder("https://mirror.gcr.io");
const poll = { timeout: 8000 };

it("follows the restart job and takes the saved settings", async () => {
  const state = daemon();
  await using screen = await render(<EngineDaemons />);
  await mirrors().fill("https://mirror.example/");
  await dns().fill("1.1.1.1");
  await screen.getByRole("button", { name: "Save and restart" }).click();
  await expect.element(screen.getByText("Docker is restarting")).toBeVisible();
  await expect
    .element(screen.getByRole("link", { name: "Open job" }))
    .toHaveAttribute("href", "/jobs/job-1");
  expect(dns().element().closest("[inert]")).not.toBeNull();
  await expect.element(dns()).toHaveValue("1.1.1.1");
  const settings = {
    ...config.settings,
    dns: ["1.1.1.1"],
    registry_mirrors: ["https://mirror.example"],
  };
  state.config = { ...config, settings };
  await expect.element(screen.getByText("Docker is restarting"), poll).not.toBeInTheDocument();
  await expect.element(mirrors()).toHaveValue("https://mirror.example");
  await expect.element(screen.getByRole("button", { name: "Save and restart" })).toBeDisabled();
  await dns().fill("9.9.9.9");
  await expect.element(screen.getByRole("button", { name: "Save and restart" })).toBeEnabled();
  expect(state.sent).toHaveLength(1);
});

it("keeps the typed settings when the restart fails", async () => {
  const state = daemon();
  await using screen = await render(<EngineDaemons />);
  await dns().fill("1.1.1.1");
  await screen.getByRole("button", { name: "Save and restart" }).click();
  await expect.element(screen.getByText("Docker is restarting")).toBeVisible();
  const settings = { ...config.settings, registry_mirrors: ["https://elsewhere.example"] };
  state.config = { ...config, settings, restart_error: "docker did not start" };
  await expect.element(screen.getByText("docker did not start"), poll).toBeVisible();
  await expect.element(dns()).toHaveValue("1.1.1.1");
  await expect.element(mirrors()).toHaveValue("https://elsewhere.example");
  await expect.element(screen.getByRole("button", { name: "Save and restart" })).toBeEnabled();
});

it("shows what a failed save has already written", async () => {
  const state = { config };
  vi.stubGlobal("fetch", async (input: Request) => {
    if (input.method !== "PUT") return json({ items: [state.config] });
    const { settings } = await input.json();
    state.config = { ...config, settings, restart_required: true };
    return json({ title: "Error", status: 500, detail: "systemctl reload docker failed" }, 500);
  });
  await using screen = await render(<EngineDaemons />);
  await mirrors().fill("https://mirror.example");
  await screen.getByRole("button", { name: "Save", exact: true }).click();
  await expect.element(screen.getByText("systemctl reload docker failed")).toBeVisible();
  await expect.element(screen.getByRole("button", { name: "Restart now" })).toBeVisible();
  await expect.element(mirrors()).toHaveValue("https://mirror.example");
  await expect.element(screen.getByRole("button", { name: "Save", exact: true })).toBeDisabled();
});

it("takes settings changed elsewhere into a form with other edits", async () => {
  await using screen = await render(<EngineDaemonCard config={config} />);
  await mirrors().fill("https://mirror.example");
  const settings = { ...config.settings, dns: ["10.0.0.53"] };
  await screen.rerender(<EngineDaemonCard config={{ ...config, settings }} />);
  await expect.element(dns()).toHaveValue("10.0.0.53");
  await expect.element(mirrors()).toHaveValue("https://mirror.example");
});
