import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import RuntimePage from "./RuntimePage";
import { clickStill } from "../../test/clickStill";

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

const agent = {
  state: "absent",
  version: "1.8.0",
  image: "quay.io/cilium/tetragon:v1.8.0@sha256:abc",
  memory_bytes: 0,
  memory_limit: 400 << 20,
  kernel: "6.12.117",
};

const stream = { connected: true, events: 1234, dropped: 0, last_event: "2026-11-18T10:00:00Z" };
const day = { critical: 1, warning: 0 };

const finding = {
  id: "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b",
  rule: "web_shell",
  severity: "critical",
  workload: "container:wp",
  binary: "/bin/sh",
  args: "-c id",
  parent: "/usr/sbin/php-fpm8.3",
  chain: ["/usr/bin/containerd-shim-runc-v2", "/usr/bin/containerd"],
  target: "-c id",
  uid: 33,
  count: 3,
  first_seen: "2026-11-18T09:00:00Z",
  last_seen: "2026-11-18T09:30:00Z",
};

type Custom = {
  id?: string;
  name: string;
  kind: string;
  severity: string;
  enabled: boolean;
  binaries?: string[];
  parents?: string[];
  args?: string;
  prefixes?: string[];
  suffixes?: string[];
  workload?: string;
};

type Settings = {
  disabled: string[];
  enabled?: string[];
  severity: Record<string, string>;
  custom: Custom[];
  ignores: { rule?: string; workload?: string; binary?: string; parent?: string; path?: string }[];
  retention_days: number;
};

function stub(status: unknown, plan?: unknown, initial?: Settings, items: unknown[] = [finding]) {
  const sent: { method: string; path: string; body: unknown }[] = [];
  let settings: Settings = initial ?? {
    disabled: [],
    severity: {},
    custom: [],
    ignores: [{ rule: "code_write", path: "/cache/" }],
    retention_days: 30,
  };
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "GET") {
      if (path === "/runtime") return respond(status);
      if (path === "/runtime/findings") return respond({ items });
      if (path === "/runtime/settings") return respond(settings);
      return respond({});
    }
    const body = input.method === "DELETE" ? null : await input.json();
    sent.push({ method: input.method, path, body });
    if (path === "/runtime/agent/plan") return respond(plan);
    if (path === "/runtime/settings") {
      const next = body as Settings;
      settings = {
        ...next,
        custom: next.custom.map((r, i) => ({
          ...r,
          id: r.id ?? `0193a1b2-0000-7000-8000-00000000000${i}`,
        })),
      };
      return respond(settings);
    }
    if (input.method === "DELETE") return new Response(null, { status: 204 });
    return respond({ job_id: "j1", status: "queued" }, 202);
  });
  return { sent, settings: () => settings };
}

const on = {
  enabled: true,
  prereq: "",
  agent: { ...agent, state: "running", memory_bytes: 120 << 20 },
  stream,
  day,
};

afterEach(() => vi.unstubAllGlobals());

describe("RuntimePage", () => {
  it("offers to turn on and shows the plan", async () => {
    const { sent } = stub(
      { enabled: false, prereq: "", agent, stream, day },
      {
        enable: true,
        changes: [{ code: "pull_image", args: ["1.8.0"] }],
        notes: [{ code: "privileged", args: [] }],
        blockers: [],
      },
    );
    await using screen = await render(<RuntimePage />, { path: "/runtime" });
    const on = screen.getByRole("button", { name: "Turn on" });
    await expect.element(on).toBeEnabled();
    await on.click();
    const dialog = screen.getByRole("dialog");
    await expect.element(dialog.getByText(/Pull the pinned Tetragon 1\.8\.0 image/)).toBeVisible();
    await expect.element(dialog.getByText(/It only watches/)).toBeVisible();
    expect(sent).toEqual([{ method: "POST", path: "/runtime/agent/plan", body: { enable: true } }]);
    await clickStill(dialog.getByRole("button", { name: "Turn on" }));
    await expect
      .poll(() => sent.at(-1))
      .toEqual({ method: "POST", path: "/runtime/agent/apply", body: { enable: true } });
  });

  it("explains why the agent cannot run", async () => {
    stub({ enabled: false, prereq: "btf", agent, stream, day });
    await using screen = await render(<RuntimePage />, { path: "/runtime" });
    await expect.element(screen.getByText(/no BTF type information/)).toBeVisible();
    await expect.element(screen.getByRole("button", { name: "Turn on" })).toBeDisabled();
    await expect.element(screen.getByRole("link", { name: /Tetragon/ })).not.toBeInTheDocument();
  });

  it("shows the agent and its failure while on", async () => {
    stub({
      enabled: true,
      prereq: "",
      agent: { ...agent, state: "stopped", error: "failed to load BPF" },
      stream: { ...stream, connected: false },
      day,
    });
    await using screen = await render(<RuntimePage />, { path: "/runtime" });
    await expect
      .element(screen.getByText(/The agent does not work: failed to load BPF/))
      .toBeVisible();
    await expect.element(screen.getByText("Stopped")).toBeVisible();
    await expect.element(screen.getByText("of 400 MB")).toBeVisible();
    await expect.element(screen.getByRole("button", { name: "Settings" })).toBeVisible();
    await expect.element(screen.getByRole("tab", { name: "Agent" })).not.toBeInTheDocument();
    await expect
      .element(screen.getByRole("link", { name: "Tetragon 1.8.0" }))
      .toHaveAttribute("href", "https://tetragon.io");
    await expect.element(screen.getByRole("button", { name: "Turn on" })).not.toBeInTheDocument();
  });

  it("warns when the event stream is down", async () => {
    stub({ ...on, stream: { ...stream, connected: false, error: "connection refused" } });
    await using screen = await render(<RuntimePage />, { path: "/runtime" });
    await expect
      .element(screen.getByText(/cannot read agent events: connection refused/))
      .toBeVisible();
  });

  it("names the row that counts findings over the limit", async () => {
    stub(on, undefined, undefined, [{ ...finding, target: "*" }]);
    await using screen = await render(<RuntimePage />, { path: "/runtime" });
    await expect.element(screen.getByText(/Others over the hourly limit/)).toBeVisible();
  });

  it("opens a finding and ignores similar ones", async () => {
    const api = stub(on);
    await using screen = await render(<RuntimePage />, { path: "/runtime" });
    await screen.getByText("Shell from a web server").click();
    const sheet = screen.getByRole("dialog", { name: "Shell from a web server" });
    await expect
      .poll(() => [...sheet.element().querySelectorAll("ol li")].map((li) => li.textContent))
      .toEqual([
        "0/bin/sh",
        "1/usr/sbin/php-fpm8.3",
        "2/usr/bin/containerd-shim-runc-v2",
        "3/usr/bin/containerd",
      ]);
    await clickStill(sheet.getByRole("button", { name: "Actions" }));
    await clickStill(screen.getByRole("menuitem", { name: "Ignore similar" }));
    const dialog = screen.getByRole("dialog", { name: "Ignore findings" });
    await expect.element(dialog.getByLabelText("Source")).toHaveValue("container:wp");
    await expect.element(dialog.getByLabelText("Binary")).toHaveValue("/bin/sh");
    await dialog.getByLabelText("Binary").fill("");
    await expect.element(dialog.getByRole("button", { name: "Ignore" })).toBeEnabled();
    await dialog.getByLabelText("Source").fill("");
    await expect.element(dialog.getByRole("button", { name: "Ignore" })).toBeDisabled();
    await dialog.getByLabelText("Source").fill("container:wp");
    await clickStill(dialog.getByRole("button", { name: "Ignore" }));
    await expect.poll(() => api.settings().ignores.length).toBe(2);
    expect(api.settings()).toEqual({
      disabled: [],
      severity: {},
      custom: [],
      ignores: [
        { rule: "code_write", path: "/cache/" },
        { rule: "web_shell", workload: "container:wp" },
      ],
      retention_days: 30,
    });
  });

  it("edits rules and ignores as one draft", async () => {
    const api = stub(on);
    await using screen = await render(<RuntimePage />, { path: "/runtime#rules" });
    const shell = screen.getByRole("switch", { name: "Shell from a web server" });
    const save = screen.getByRole("button", { name: "Save" });
    await expect.element(shell).toBeChecked();
    await expect.element(save).toBeDisabled();

    await shell.click();
    await expect.element(shell).not.toBeChecked();
    await expect.element(save).toBeEnabled();
    await shell.click();
    await expect.element(save).toBeDisabled();

    await screen.getByRole("button", { name: "Delete" }).click();
    await expect.element(screen.getByText("/cache/")).not.toBeInTheDocument();
    await expect.element(save).toBeEnabled();
    await screen.getByRole("button", { name: "Cancel" }).click();
    await expect.element(screen.getByText("/cache/")).toBeVisible();
    await expect.element(save).toBeDisabled();

    await screen.getByRole("switch", { name: "Code file written" }).click();
    await screen.getByRole("button", { name: "Add" }).click();
    const dialog = screen.getByRole("dialog", { name: "Ignore findings" });
    await dialog.getByLabelText("Path contains").fill("/uploads/");
    await clickStill(dialog.getByRole("button", { name: "Ignore" }));
    await expect.element(dialog).not.toBeInTheDocument();
    await expect.element(screen.getByText("/uploads/")).toBeVisible();
    expect(api.sent.filter((r) => r.path === "/runtime/settings")).toEqual([]);

    await save.click();
    await expect.poll(() => api.sent.filter((r) => r.path === "/runtime/settings").length).toBe(1);
    expect(api.settings()).toEqual({
      disabled: ["code_write"],
      severity: {},
      custom: [],
      ignores: [{ rule: "code_write", path: "/cache/" }, { path: "/uploads/" }],
      retention_days: 30,
    });
    await expect.element(save).toBeDisabled();
  });

  it("turns noisy rules on through enabled and leaves the rest in disabled", async () => {
    const api = stub(on);
    await using screen = await render(<RuntimePage />, { path: "/runtime#rules" });
    const app = screen.getByRole("switch", { name: "Shell from an app" });
    const host = screen.getByRole("switch", { name: "Shell from a host service" });
    const kernel = screen.getByRole("switch", { name: "Code loaded into the kernel" });
    const save = screen.getByRole("button", { name: "Save" });
    await expect.element(app).not.toBeChecked();
    await expect.element(host).not.toBeChecked();
    await expect.element(kernel).toBeChecked();
    const noisy = screen.getByText("Noisy", { exact: true });
    await expect.poll(() => noisy.elements().length).toBe(2);

    await app.click();
    await host.click();
    await expect.element(app).toBeChecked();
    await app.click();
    await expect.element(app).not.toBeChecked();
    await app.click();
    await kernel.click();
    await save.click();
    await expect.poll(() => api.sent.filter((r) => r.path === "/runtime/settings").length).toBe(1);
    const saved = api.settings();
    expect([saved.disabled, [...(saved.enabled ?? [])].sort()]).toEqual([
      ["kernel_load"],
      ["app_shell", "host_shell"],
    ]);
    await expect.element(save).toBeDisabled();

    await host.click();
    await kernel.click();
    await save.click();
    await expect.poll(() => api.sent.filter((r) => r.path === "/runtime/settings").length).toBe(2);
    expect([api.settings().disabled, api.settings().enabled]).toEqual([[], ["app_shell"]]);
  });

  const toggles = [
    "Shell from a web server",
    "Code file written",
    "Code loaded into the kernel",
    "Shell from an app",
    "Shell from a host service",
  ];

  async function renderToggles() {
    stub(on, undefined, {
      disabled: ["code_write", "web_shell"],
      enabled: ["app_shell", "host_shell"],
      severity: {},
      custom: [],
      ignores: [],
      retention_days: 30,
    });
    const screen = await render(<RuntimePage />, { path: "/runtime#rules" });
    await expect.element(screen.getByRole("switch", { name: toggles[0] })).not.toBeChecked();
    return screen;
  }

  it.each([
    ["in order", toggles],
    ["in reverse", [...toggles].reverse()],
    ["shuffled", [toggles[1], toggles[3], toggles[0], toggles[4], toggles[2]]],
  ])("returns to a clean draft after a toggle round trip %s", async (_, order) => {
    await using screen = await renderToggles();
    const save = screen.getByRole("button", { name: "Save" });
    for (const name of order) await screen.getByRole("switch", { name }).click();
    await expect.element(save).toBeEnabled();
    for (const name of order) await screen.getByRole("switch", { name }).click();
    await expect.element(save).toBeDisabled();
  });

  it("returns to a clean draft after toggling each rule twice", async () => {
    await using screen = await renderToggles();
    const save = screen.getByRole("button", { name: "Save" });
    for (const name of toggles) {
      await screen.getByRole("switch", { name }).click();
      await screen.getByRole("switch", { name }).click();
      await expect.element(save).toBeDisabled();
    }
  });

  it("ignores a host shell finding by its parent", async () => {
    const hostShell = {
      ...finding,
      id: "0193a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5c",
      rule: "host_shell",
      severity: "warning",
      workload: "host",
      binary: "/bin/sh",
      parent: "/usr/sbin/networkd-dispatcher",
      chain: ["/usr/lib/systemd/systemd"],
      target: "networkd-dispatcher → sh",
    };
    const api = stub(on, undefined, undefined, [hostShell]);
    await using screen = await render(<RuntimePage />, { path: "/runtime" });
    await screen.getByText("Shell from a host service").click();
    const sheet = screen.getByRole("dialog", { name: "Shell from a host service" });
    await clickStill(sheet.getByRole("button", { name: "Actions" }));
    await clickStill(screen.getByRole("menuitem", { name: "Ignore similar" }));
    const dialog = screen.getByRole("dialog", { name: "Ignore findings" });
    await expect.element(dialog.getByLabelText("Parent")).toHaveValue("networkd-dispatcher");
    await dialog.getByLabelText("Binary").fill("");
    await dialog.getByLabelText("Source").fill("");
    await expect.element(dialog.getByRole("button", { name: "Ignore" })).toBeEnabled();
    await dialog.getByLabelText("Parent").fill("");
    await expect.element(dialog.getByRole("button", { name: "Ignore" })).toBeDisabled();
    await dialog.getByLabelText("Parent").fill("networkd-dispatcher");
    await clickStill(dialog.getByRole("button", { name: "Ignore" }));
    await expect.poll(() => api.settings().ignores.length).toBe(2);
    expect(api.settings().ignores[1]).toEqual({
      rule: "host_shell",
      parent: "networkd-dispatcher",
    });
  });

  it("adds, edits and deletes custom rules in the draft", async () => {
    const api = stub(on);
    await using screen = await render(<RuntimePage />, { path: "/runtime#rules" });
    const save = screen.getByRole("button", { name: "Save" });
    const saves = () => api.sent.filter((r) => r.path === "/runtime/settings");
    await expect.element(save).toBeDisabled();

    await screen.getByRole("button", { name: "Add rule" }).click();
    let sheet = screen.getByRole("dialog", { name: "Add rule" });
    await clickStill(sheet.getByRole("button", { name: "Apply" }));
    await expect.element(sheet.getByText("Enter a name.")).toBeVisible();
    await expect.element(sheet.getByText("Set a program or a parent program.")).toBeVisible();
    await sheet.getByLabelText("Name").fill("curl from the app");
    await expect.element(sheet.getByText("Enter a name.")).not.toBeInTheDocument();
    await clickStill(sheet.getByLabelText("Parent program"));
    await userEvent.keyboard("node{Enter}");
    await clickStill(sheet.getByLabelText("Program"));
    await userEvent.keyboard("curl /usr/bin/wget{Enter}");
    await sheet.getByLabelText("Arguments contain").fill(" -T ");
    await clickStill(sheet.getByRole("tab", { name: "Critical" }));
    await clickStill(sheet.getByRole("button", { name: "Apply" }));
    await expect.element(sheet).not.toBeInTheDocument();
    await expect.element(screen.getByText("curl from the app")).toBeVisible();
    await expect.element(screen.getByText('node → curl, /usr/bin/wget "-T"')).toBeVisible();
    await expect.element(save).toBeEnabled();
    expect(saves()).toEqual([]);

    await screen.getByRole("button", { name: "Add rule" }).click();
    sheet = screen.getByRole("dialog", { name: "Add rule" });
    await sheet.getByLabelText("Name").fill("env files");
    await clickStill(sheet.getByRole("radio", { name: /File written/ }));
    await clickStill(sheet.getByLabelText("Path starts with"));
    await userEvent.keyboard("app/{Enter}");
    await clickStill(sheet.getByRole("button", { name: "Apply" }));
    await expect.element(sheet.getByText("A path start begins with /.")).toBeVisible();
    await clickStill(sheet.getByRole("button", { name: "app/", exact: true }));
    await clickStill(sheet.getByLabelText("Path ends with"));
    await userEvent.keyboard(".env{Enter}");
    await sheet.getByLabelText("Source").fill("container:wp");
    await clickStill(sheet.getByRole("button", { name: "Apply" }));
    await expect.element(sheet).not.toBeInTheDocument();
    await expect.element(screen.getByText("container:wp · ….env")).toBeVisible();

    await save.click();
    await expect.poll(() => saves().length).toBe(1);
    expect(saves()[0]!.body).toEqual({
      disabled: [],
      severity: {},
      custom: [
        {
          name: "curl from the app",
          kind: "exec",
          severity: "critical",
          enabled: true,
          binaries: ["curl", "/usr/bin/wget"],
          parents: ["node"],
          args: "-T",
        },
        {
          name: "env files",
          kind: "write",
          severity: "warning",
          enabled: true,
          suffixes: [".env"],
          workload: "container:wp",
        },
      ],
      ignores: [{ rule: "code_write", path: "/cache/" }],
      retention_days: 30,
    });
    await expect.element(save).toBeDisabled();
  });

  it("keeps a changed built-in severity in the draft", async () => {
    const api = stub(on);
    await using screen = await render(<RuntimePage />, { path: "/runtime#rules" });
    const save = screen.getByRole("button", { name: "Save" });
    await expect.element(save).toBeDisabled();

    await screen.getByText("Code file written").first().click();
    const sheet = screen.getByRole("dialog", { name: "Code file written" });
    await expect.element(sheet.getByText("Default: Warning.")).toBeVisible();
    await clickStill(sheet.getByRole("tab", { name: "Info" }));
    await clickStill(sheet.getByRole("button", { name: "Apply" }));
    await expect.element(sheet).not.toBeInTheDocument();
    await expect.element(save).toBeEnabled();

    await save.click();
    await expect.poll(() => api.settings().severity).toEqual({ code_write: "info" });
    expect(api.settings().custom).toEqual([]);
    await expect.element(save).toBeDisabled();
  });

  it("edits, toggles and deletes saved custom rules", async () => {
    const ids = ["0193a1b2-0000-7000-8000-0000000000a0", "0193a1b2-0000-7000-8000-0000000000a1"];
    const api = stub(on, undefined, {
      disabled: [],
      severity: { code_write: "info" },
      custom: [
        {
          id: ids[0],
          name: "curl from the app",
          kind: "exec",
          severity: "critical",
          enabled: true,
          binaries: ["curl", "/usr/bin/wget"],
          parents: ["node"],
          args: "-T",
        },
        {
          id: ids[1],
          name: "env files",
          kind: "write",
          severity: "warning",
          enabled: true,
          suffixes: [".env"],
          workload: "container:wp",
        },
      ],
      ignores: [{ rule: "code_write", path: "/cache/" }],
      retention_days: 30,
    });
    await using screen = await render(<RuntimePage />, { path: "/runtime#rules" });
    const save = screen.getByRole("button", { name: "Save" });
    const saves = () => api.sent.filter((r) => r.path === "/runtime/settings");
    await expect.element(save).toBeDisabled();

    await screen.getByRole("switch", { name: "env files" }).click();
    await screen.getByText("curl from the app").first().click();
    let sheet = screen.getByRole("dialog", { name: "Edit rule" });
    await expect.element(sheet.getByLabelText("Name")).toHaveValue("curl from the app");
    await clickStill(sheet.getByRole("radio", { name: /File written/ }));
    await clickStill(sheet.getByRole("radio", { name: /Process starts/ }));
    await sheet.getByLabelText("Name").fill("curl");
    await clickStill(sheet.getByRole("button", { name: "Apply" }));
    await expect.element(sheet).not.toBeInTheDocument();

    await screen.getByText("Shell from a web server").first().click();
    sheet = screen.getByRole("dialog", { name: "Shell from a web server" });
    await clickStill(sheet.getByRole("tab", { name: "Critical" }));
    await clickStill(sheet.getByRole("button", { name: "Apply" }));
    await expect.element(sheet).not.toBeInTheDocument();

    await save.click();
    await expect.poll(() => saves().length).toBe(1);
    const second = saves()[0]!.body as Settings;
    expect(second.severity).toEqual({ code_write: "info" });
    expect(second.custom.map((r) => [r.id, r.name, r.enabled, r.binaries])).toEqual([
      [ids[0], "curl", true, ["curl", "/usr/bin/wget"]],
      [ids[1], "env files", false, undefined],
    ]);

    await screen.getByText("env files").first().click();
    sheet = screen.getByRole("dialog", { name: "Edit rule" });
    await clickStill(sheet.getByRole("button", { name: "Delete" }));
    await expect.element(sheet).not.toBeInTheDocument();
    await expect.element(screen.getByText("env files")).not.toBeInTheDocument();
    await screen.getByRole("button", { name: "Cancel" }).click();
    await expect.element(screen.getByText("env files")).toBeVisible();
    await expect.element(save).toBeDisabled();
    expect(saves().length).toBe(1);
  });

  it("drops ignores of a deleted custom rule", async () => {
    const id = "0193a1b2-0000-7000-8000-0000000000aa";
    const api = stub(on, undefined, {
      disabled: [],
      severity: {},
      custom: [
        { id, name: "curl", kind: "exec", severity: "info", enabled: true, binaries: ["curl"] },
      ],
      ignores: [
        { rule: id, workload: "host" },
        { rule: "web_shell", workload: "host" },
      ],
      retention_days: 30,
    });
    await using screen = await render(<RuntimePage />, { path: "/runtime#rules" });
    await screen.getByText("curl", { exact: true }).first().click();
    const sheet = screen.getByRole("dialog", { name: "Edit rule" });
    await clickStill(sheet.getByRole("button", { name: "Delete" }));
    await expect.element(sheet).not.toBeInTheDocument();
    await screen.getByRole("button", { name: "Save" }).click();
    await expect.poll(() => api.sent.length).toBe(1);
    expect(api.sent[0]!.body).toMatchObject({
      custom: [],
      ignores: [{ rule: "web_shell", workload: "host" }],
    });
  });

  it("warns about a refused custom policy", async () => {
    stub({ ...on, stream: { ...stream, custom_error: "policy too large" } });
    await using screen = await render(<RuntimePage />, { path: "/runtime#rules" });
    await expect
      .element(screen.getByText(/refused your file rules: policy too large/))
      .toBeVisible();
  });

  it("names custom findings by their rule", async () => {
    const custom = { ...finding, rule: "0193a1b2-0000-7000-8000-0000000000aa", severity: "info" };
    stub(on, undefined, undefined, [
      { ...custom, id: "0193a1b2-0000-7000-8000-0000000000b1", rule_name: "curl" },
      { ...custom, id: "0193a1b2-0000-7000-8000-0000000000b2", target: "gone" },
    ]);
    await using screen = await render(<RuntimePage />, { path: "/runtime" });
    await expect.element(screen.getByText("Deleted rule")).toBeVisible();
    await screen.getByText("curl", { exact: true }).click();
    const sheet = screen.getByRole("dialog", { name: "curl" });
    await expect.element(sheet.getByText("One of your rules matched.")).toBeVisible();
    await expect.element(sheet.getByText("Info")).toBeVisible();
  });

  it("keeps agent facts, retention and clearing in the settings sheet", async () => {
    const api = stub(on, {
      enable: false,
      changes: [{ code: "remove_agent", args: [] }],
      notes: [],
      blockers: [],
    });
    await using screen = await render(<RuntimePage />, { path: "/runtime#rules" });
    const shell = screen.getByRole("switch", { name: "Shell from a web server" });
    const pageSave = screen.getByRole("button", { name: "Save", exact: true }).first();
    await shell.click();
    await expect.element(pageSave).toBeEnabled();

    await screen.getByRole("button", { name: "Settings" }).click();
    const sheet = screen.getByRole("dialog", { name: "Runtime security settings" });
    await expect.element(sheet.getByText(agent.image)).toBeVisible();
    await expect.element(sheet.getByText("1,234")).toBeVisible();
    await expect.element(sheet.getByText("Connected")).toBeVisible();
    await expect.element(sheet.getByLabelText("Keep findings")).toHaveValue(30);
    await sheet.getByLabelText("Keep findings").fill("14");
    await clickStill(sheet.getByRole("button", { name: "Save" }));
    await expect.poll(() => api.settings().retention_days).toBe(14);
    expect(api.settings().disabled).toEqual([]);

    await userEvent.keyboard("{Escape}");
    await expect.element(sheet).not.toBeInTheDocument();
    await expect.element(shell).not.toBeChecked();
    await expect.element(pageSave).toBeEnabled();
    await pageSave.click();
    await expect.poll(() => api.settings().disabled).toEqual(["web_shell"]);
    expect(api.settings().retention_days).toBe(14);
    await expect.element(pageSave).toBeDisabled();

    await screen.getByRole("button", { name: "Settings" }).click();
    const again = screen.getByRole("dialog", { name: "Runtime security settings" });
    await clickStill(again.getByRole("button", { name: "Delete" }));
    const confirm = screen.getByRole("alertdialog", { name: "Delete all findings?" });
    await clickStill(confirm.getByRole("button", { name: "Delete" }));
    await expect
      .poll(() => api.sent.some((r) => r.method === "DELETE" && r.path === "/runtime/findings"))
      .toBe(true);

    await clickStill(again.getByRole("button", { name: "Turn off" }));
    await expect
      .poll(() => api.sent.at(-1))
      .toEqual({ method: "POST", path: "/runtime/agent/plan", body: { enable: false } });
    await expect.element(again).not.toBeInTheDocument();
  });
});
