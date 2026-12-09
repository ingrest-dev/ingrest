import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { Button } from "@/components/ui/button";
import { tx } from "@/i18n";
import ChannelSheet from "./ChannelSheet";
import RuleSheet from "./RuleSheet";
import type { AlertChannel, AlertRule } from "@/api/gen";

type Surface = (p: { open: boolean; onOpenChange: (v: boolean) => void }) => React.ReactNode;

function Harness({ surface: Surface }: { surface: Surface }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <Button
        type="button"
        onClick={() => {
          setOpen(true);
        }}
      >
        Open
      </Button>
      <Surface open={open} onOpenChange={setOpen} />
    </>
  );
}

beforeEach(() => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(JSON.stringify({ expression: "cpu > 90" }), {
        headers: { "Content-Type": "application/json" },
      }),
  );
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function expectFooter() {
  const buttons = [
    ...page.getByRole("dialog").element().querySelectorAll("[data-slot=sheet-footer] button"),
  ];
  expect(buttons.length).toBeGreaterThan(1);
  for (const b of buttons) expect(Math.round(b.getBoundingClientRect().height)).toBe(32);
}

const surfaces: [string, Surface, string][] = [
  ["channel", (p) => <ChannelSheet {...p} />, "alerts.channel.name"],
  ["rule", (p) => <RuleSheet channels={[]} {...p} />, "alerts.rule.name"],
];

describe("alert sheets", () => {
  for (const [name, surface, label] of surfaces) {
    it(`opens the ${name} form as a sheet and resets it on reopen`, async () => {
      await page.viewport(1440, 900);
      await using screen = await render(<Harness surface={surface} />);
      const open = screen.getByRole("button", { name: "Open" });
      await userEvent.click(open);
      const sheet = page.getByRole("dialog");
      await expect.element(sheet).toBeVisible();
      expect(sheet.element().getAttribute("data-slot")).toBe("sheet-content");
      expect(Math.round(sheet.element().getBoundingClientRect().width)).toBe(560);
      expectFooter();
      const field = page.getByLabelText(tx(label));
      await userEvent.fill(field, "temp");
      await expect.element(field).toHaveValue("temp");
      await userEvent.click(page.getByRole("button", { name: tx("common.cancel") }));
      await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
      await userEvent.click(open);
      await expect.element(page.getByLabelText(tx(label))).toHaveValue("");
      await userEvent.fill(page.getByLabelText(tx(label)), "again");
      await expect.element(page.getByLabelText(tx(label))).toHaveValue("again");
      expectFooter();
    });
  }

  it("shows the rule expression inside the sheet", async () => {
    await using screen = await render(
      <Harness surface={(p) => <RuleSheet channels={[]} {...p} />} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    await expect.element(page.getByRole("dialog").getByText("cpu > 90")).toBeVisible();
  });

  it("picks the rule kind by search and applies its defaults each time", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(
      <Harness surface={(p) => <RuleSheet channels={[]} {...p} />} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    const trigger = page.getByLabelText(tx("alerts.rule.kind"));
    const threshold = () =>
      page.getByRole("dialog").element().querySelector<HTMLInputElement>("#ar-threshold");
    const target = () =>
      page.getByRole("dialog").element().querySelector<HTMLInputElement>("#ar-target");
    const state = async (kind: string, value: string | null, hasTarget: boolean) => {
      await expect.element(trigger).toHaveTextContent(tx(`alerts.choices.${kind}`));
      await expect.poll(() => threshold()?.value ?? null).toBe(value);
      expect(!!target()).toBe(hasTarget);
      if (hasTarget) expect(target()!.value).toBe("");
    };
    const pick = async (search: string, kind: string) => {
      await userEvent.click(trigger);
      const box = page.getByPlaceholder(tx("alerts.rule.kindSearch"));
      await userEvent.fill(box, search);
      await expect
        .element(page.getByRole("option", { name: new RegExp(`^${tx(`alerts.choices.${kind}`)}`) }))
        .toBeVisible();
      expect(page.getByRole("option").elements().length).toBeLessThan(10);
      await userEvent.click(
        page.getByRole("option", { name: new RegExp(`^${tx(`alerts.choices.${kind}`)}`) }),
      );
      await expect.element(box).not.toBeInTheDocument();
    };
    await state("cpu", "90", false);
    await pick("certificate", "cert");
    await state("cert", "14", true);
    await userEvent.fill(target()!, "example.com");
    await pick("inodes", "disk");
    await state("disk", "85", true);
    await pick("systemd", "host_units");
    await state("host_units", null, true);
    await pick("NTP", "time_sync");
    await state("time_sync", null, false);
    await pick("tunnel", "node_offline");
    await state("node_offline", null, true);
    await pick("cpu", "cpu");
    await state("cpu", "90", false);
  });

  it("keeps the kind fixed when editing a rule", async () => {
    const rule = {
      id: "r1",
      kind: "cert",
      channels: [],
      channels_only: false,
      created_at: "",
      updated_at: "",
      enabled: true,
      expression: "",
      firing: 0,
      params: { threshold: 7 },
      severity: "warning",
    } as AlertRule;
    await using screen = await render(
      <Harness surface={(p) => <RuleSheet rule={rule} channels={[]} {...p} />} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    const trigger = page.getByLabelText(tx("alerts.rule.kind"));
    await expect.element(trigger).toHaveTextContent(tx("alerts.choices.cert"));
    await expect.element(trigger).toBeDisabled();
  });

  it("preselects unsubscribed channels, shows severity subscribers and sends exactly the picked ones", async () => {
    await page.viewport(1440, 900);
    const sent: { channels: string[]; channels_only?: boolean }[] = [];
    vi.stubGlobal("fetch", async (input: Request) => {
      if (input.method === "POST" && new URL(input.url).pathname.endsWith("/alerts/rules"))
        sent.push(await input.json());
      return new Response(JSON.stringify({ expression: "cpu > 90", name: "x" }), {
        headers: { "Content-Type": "application/json" },
      });
    });
    const channels = [
      { id: "c1", name: "ops mail", service: "smtp", enabled: true, min_severity: "warning" },
      { id: "c2", name: "phone", service: "ntfy", enabled: true, min_severity: "none" },
      { id: "c3", name: "old hook", service: "generic", enabled: false, min_severity: "info" },
    ] as AlertChannel[];
    await using screen = await render(
      <Harness surface={(p) => <RuleSheet channels={channels} {...p} />} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    const chip = (name: string) => page.getByRole("button", { name });
    const pressed = async (expected: string[]) => {
      for (const c of channels)
        await expect
          .element(chip(c.name))
          .toHaveAttribute("aria-pressed", String(expected.includes(c.name)));
      for (const c of channels)
        expect(Math.round(chip(c.name).element().getBoundingClientRect().height)).toBe(24);
    };
    const dialog = page.getByRole("dialog");
    const bySeverity = (names: string | null) =>
      expect
        .poll(
          () =>
            [...dialog.element().querySelectorAll("[data-slot=field-description]")]
              .map((e) => e.textContent ?? "")
              .find((x) => x.startsWith("Also by severity")) ?? null,
        )
        .toBe(names === null ? null : `Also by severity: ${names}`);
    const severity = (v: string) =>
      userEvent.click(dialog.getByRole("tab", { name: tx(`alerts.severity.${v}`), exact: true }));
    const panelOnly = dialog.getByText(tx("alerts.rule.channelsHint"));
    await pressed(["phone"]);
    await bySeverity("ops mail");
    await severity("info");
    await bySeverity(null);
    await userEvent.click(chip("phone"));
    await pressed([]);
    await expect.element(panelOnly).toBeVisible();
    await severity("critical");
    await bySeverity("ops mail");
    await userEvent.click(chip("phone"));
    await pressed(["phone"]);
    await bySeverity("ops mail");
    await userEvent.click(chip("old hook"));
    await pressed(["phone", "old hook"]);
    await userEvent.click(chip("ops mail"));
    await pressed(["phone", "old hook", "ops mail"]);
    await bySeverity(null);
    await userEvent.click(chip("ops mail"));
    await pressed(["phone", "old hook"]);
    await bySeverity("ops mail");
    const only = dialog.getByRole("switch", { name: tx("alerts.rule.channelsOnly") });
    await userEvent.click(only);
    await bySeverity(null);
    await userEvent.click(page.getByRole("button", { name: tx("alerts.rule.create") }));
    await expect.poll(() => sent.length).toBe(1);
    expect(sent[0]!.channels.toSorted()).toEqual(["c2", "c3"]);
    expect(sent[0]!.channels_only).toBe(true);
  });

  it("edits ssh login mode and exceptions and shows a refused entry", async () => {
    await page.viewport(1440, 900);
    const sent: AlertRule["params"][] = [];
    vi.stubGlobal("fetch", async (input: Request) => {
      const json = (body: unknown, status = 200) =>
        new Response(JSON.stringify(body), {
          status,
          headers: { "Content-Type": "application/json" },
        });
      if (input.method === "POST" && new URL(input.url).pathname.endsWith("/alerts/rules")) {
        const b = (await input.json()) as AlertRule;
        sent.push(b.params);
        if (b.params.except?.includes("ci@"))
          return json(
            {
              status: 422,
              detail: "params.except: invalid",
              errors: [{ location: "body.params.except", message: '"ci@" is not a user name' }],
            },
            422,
          );
        return json({ ...b, id: "r1", expression: "ssh.login" });
      }
      return json({ expression: "ssh.login.new_ip" });
    });
    await using screen = await render(
      <Harness surface={(p) => <RuleSheet channels={[]} {...p} />} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    await userEvent.click(page.getByLabelText(tx("alerts.rule.kind")));
    await userEvent.fill(page.getByPlaceholder(tx("alerts.rule.kindSearch")), "ssh");
    await userEvent.click(
      page.getByRole("option", { name: new RegExp(`^${tx("alerts.choices.ssh_login")}`) }),
    );
    await expect
      .element(page.getByPlaceholder(tx("alerts.rule.kindSearch")))
      .not.toBeInTheDocument();
    const mode = (v: string) => page.getByRole("tab", { name: tx(`alerts.rule.sshModes.${v}`) });
    await expect.element(mode("new_ip")).toHaveAttribute("aria-selected", "true");
    expect(page.getByRole("dialog").element().querySelector("#ar-target")).toBeNull();
    const input = page.getByLabelText(tx("alerts.rule.sshExcept"));
    const tags = () =>
      [...document.querySelectorAll("[data-slot=tags-input] button")].map(
        (b) => document.getElementById(b.getAttribute("aria-labelledby") ?? "")?.textContent,
      );
    await userEvent.fill(input, "deploy");
    await userEvent.keyboard("{Enter}");
    await userEvent.fill(input, "10.0.0.0/8");
    await userEvent.keyboard("{Enter}");
    await expect.poll(tags).toEqual(["deploy", "10.0.0.0/8"]);
    await userEvent.click(mode("every"));
    await expect.element(mode("every")).toHaveAttribute("aria-selected", "true");
    await userEvent.fill(input, "ci@");
    await userEvent.keyboard("{Enter}");
    await expect.poll(tags).toEqual(["deploy", "10.0.0.0/8", "ci@"]);
    await userEvent.click(page.getByRole("button", { name: tx("alerts.rule.create") }));
    await expect.poll(() => sent.length).toBe(1);
    expect(sent[0]).toEqual({ mode: "every", except: ["deploy", "10.0.0.0/8", "ci@"] });
    await expect
      .element(page.getByRole("dialog").getByText('"ci@" is not a user name'))
      .toBeVisible();
    await userEvent.click(page.getByRole("button", { name: "ci@", exact: true }));
    await expect.poll(tags).toEqual(["deploy", "10.0.0.0/8"]);
    await userEvent.click(mode("new_ip"));
    await userEvent.click(page.getByRole("button", { name: tx("alerts.rule.create") }));
    await expect.poll(() => sent.length).toBe(2);
    expect(sent[1]).toEqual({ mode: "new_ip", except: ["deploy", "10.0.0.0/8"] });
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
  });
  it("switches between ssh and token address rules with their own modes", async () => {
    await page.viewport(1440, 900);
    const sent: AlertRule["params"][] = [];
    vi.stubGlobal("fetch", async (input: Request) => {
      const json = (body: unknown) =>
        new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
      if (input.method === "POST" && new URL(input.url).pathname.endsWith("/alerts/rules")) {
        const b = (await input.json()) as AlertRule;
        sent.push(b.params);
        return json({ ...b, id: "r1", expression: "token.new_asn" });
      }
      return json({ expression: "token.new_asn" });
    });
    await using screen = await render(
      <Harness surface={(p) => <RuleSheet channels={[]} {...p} />} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    const pick = async (search: string, choice: string) => {
      await userEvent.click(page.getByLabelText(tx("alerts.rule.kind")));
      await userEvent.fill(page.getByPlaceholder(tx("alerts.rule.kindSearch")), search);
      await userEvent.click(
        page.getByRole("option", { name: new RegExp(`^${tx(`alerts.choices.${choice}`)}`) }),
      );
      await expect
        .element(page.getByPlaceholder(tx("alerts.rule.kindSearch")))
        .not.toBeInTheDocument();
    };
    const tags = () =>
      [...document.querySelectorAll("[data-slot=tags-input] button")].map(
        (b) => document.getElementById(b.getAttribute("aria-labelledby") ?? "")?.textContent,
      );
    const input = () => page.getByLabelText(tx("alerts.rule.sshExcept"));
    await pick("ssh", "ssh_login");
    await userEvent.click(page.getByRole("tab", { name: tx("alerts.rule.sshModes.every") }));
    await userEvent.fill(input(), "deploy");
    await userEvent.keyboard("{Enter}");
    await expect.poll(tags).toEqual(["deploy"]);
    await pick("token", "token_new_ip");
    const mode = (v: string) => page.getByRole("tab", { name: tx(`alerts.rule.tokenModes.${v}`) });
    await expect.element(mode("new_asn")).toHaveAttribute("aria-selected", "true");
    await expect
      .element(page.getByRole("tab", { name: tx("alerts.rule.sshModes.every") }))
      .not.toBeInTheDocument();
    await expect.poll(tags).toEqual([]);
    await expect.element(page.getByText(tx("alerts.rule.tokenExceptHint"))).toBeVisible();
    await userEvent.fill(input(), "oauth-codex@10.0.0.0/8");
    await userEvent.keyboard("{Enter}");
    await userEvent.click(page.getByRole("button", { name: tx("alerts.rule.create") }));
    await expect.poll(() => sent.length).toBe(1);
    expect(sent[0]).toEqual({ mode: "new_asn", except: ["oauth-codex@10.0.0.0/8"] });
  });
});
