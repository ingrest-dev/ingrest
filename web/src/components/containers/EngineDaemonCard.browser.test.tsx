import { afterEach, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import type { EngineConfig } from "@/api/gen";
import { render } from "../../../test/render";
import EngineDaemonCard from "./EngineDaemonCard";

afterEach(() => page.viewport(1440, 900));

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
