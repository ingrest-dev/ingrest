import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { render } from "../../../test/render";
import { Button } from "@/components/ui/button";
import { tx } from "@/i18n";
import DenySheet from "./DenySheet";
import ForwardSheet from "./ForwardSheet";
import RuleSheet from "./RuleSheet";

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
      new Response(JSON.stringify({ items: [] }), {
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
  ["rule", (p) => <RuleSheet {...p} />, "fw-comment"],
  ["deny", (p) => <DenySheet {...p} />, "deny-comment"],
  ["forward", (p) => <ForwardSheet {...p} />, "fwd-comment"],
];

describe("firewall sheets", () => {
  for (const [name, surface, id] of surfaces) {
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
      const comment = page.getByLabelText(tx("firewall.comment"));
      expect(comment.element().id).toBe(id);
      await userEvent.fill(comment, "temp");
      await expect.element(comment).toHaveValue("temp");
      await userEvent.click(page.getByRole("button", { name: tx("common.cancel") }));
      await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
      await userEvent.click(open);
      await expect.element(page.getByLabelText(tx("firewall.comment"))).toHaveValue("");
      await userEvent.fill(page.getByLabelText(tx("firewall.comment")), "again");
      await expect.element(page.getByLabelText(tx("firewall.comment"))).toHaveValue("again");
      expectFooter();
    });
  }

  const withServerError: [string, Surface][] = [
    ["rule", (p) => <RuleSheet {...p} serverErrors={{ comment: "server says no" }} />],
    ["deny", (p) => <DenySheet {...p} serverErrors={{ comment: "server says no" }} />],
    ["forward", (p) => <ForwardSheet {...p} serverErrors={{ comment: "server says no" }} />],
  ];
  for (const [name, surface] of withServerError) {
    it(`clears a server error of the ${name} sheet once the comment changes`, async () => {
      await using screen = await render(<Harness surface={surface} />);
      await userEvent.click(screen.getByRole("button", { name: "Open" }));
      await expect.element(page.getByText("server says no")).toBeVisible();
      await userEvent.fill(page.getByLabelText(tx("firewall.comment")), "fixed");
      await expect.element(page.getByText("server says no")).not.toBeInTheDocument();
    });
  }

  it("offers deny presets as chips", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<Harness surface={(p) => <DenySheet {...p} />} />);
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    const preset = page.getByRole("button", { name: tx("firewall.deny.presets.smtp") });
    await expect.element(preset).toBeVisible();
    expect(preset.element().hasAttribute("data-chip")).toBe(true);
    expect(Math.round(preset.element().getBoundingClientRect().height)).toBe(24);
  });

  it("focuses the first field of the forward sheet", async () => {
    await using screen = await render(<Harness surface={(p) => <ForwardSheet {...p} />} />);
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    await expect.element(page.getByLabelText(tx("firewall.forward.port"))).toHaveFocus();
  });

  it("submits the rule sheet with Enter", async () => {
    const onSave = vi.fn();
    await using screen = await render(
      <Harness surface={(p) => <RuleSheet {...p} onSave={onSave} />} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    await userEvent.fill(page.getByLabelText(tx("firewall.rule.ports")), "8080");
    await userEvent.keyboard("{Enter}");
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ ports: "8080" }));
  });

  it("carries port, protocol, comment and the enabled switch into the saved rule", async () => {
    const onSave = vi.fn();
    await using screen = await render(
      <Harness surface={(p) => <RuleSheet {...p} onSave={onSave} />} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    const ports = page.getByLabelText(tx("firewall.rule.ports"));
    await userEvent.fill(ports, "8080");
    await userEvent.click(page.getByRole("tab", { name: "UDP" }));
    await userEvent.fill(ports, "8080, 9000");
    await userEvent.click(page.getByRole("tab", { name: "TCP" }));
    await userEvent.click(page.getByRole("tab", { name: "UDP" }));
    await userEvent.fill(page.getByLabelText(tx("firewall.comment")), " dns ");
    const enabled = page.getByRole("switch", { name: tx("firewall.ruleEnabled") });
    await expect.element(enabled).toBeChecked();
    await userEvent.click(enabled);
    await expect.element(enabled).not.toBeChecked();
    await userEvent.click(page.getByRole("button", { name: tx("firewall.rule.toDraft") }));
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({
        ports: "8080,9000",
        protocol: "udp",
        comment: "dns",
        disabled: true,
      }),
    );
  });

  it("checks sources against the chosen IP version and saves the family", async () => {
    const onSave = vi.fn();
    const rule = {
      key: "r1",
      id: "r1",
      disabled: false,
      family: "any" as const,
      protocol: "tcp" as const,
      ports: "22",
      sources: ["198.51.100.0/24"],
      iface: "",
      action: "drop" as const,
      comment: "",
      removed: false,
    };
    await using screen = await render(
      <Harness surface={(p) => <RuleSheet {...p} rule={rule} onSave={onSave} />} />,
    );
    await userEvent.click(screen.getByRole("button", { name: "Open" }));
    const save = page.getByRole("button", { name: tx("firewall.rule.toDraft") });
    await expect.element(save).toBeEnabled();
    await userEvent.click(page.getByRole("tab", { name: "IPv6" }));
    await expect.element(page.getByText(tx("firewall.rule.familySource"))).toBeVisible();
    await expect.element(save).toBeDisabled();
    await userEvent.click(page.getByRole("tab", { name: "IPv4" }));
    await expect.element(page.getByText(tx("firewall.rule.familySource"))).not.toBeInTheDocument();
    await expect
      .element(page.getByText("ip saddr 198.51.100.0/24 meta nfproto ipv4 tcp dport 22 drop"))
      .toBeVisible();
    await userEvent.click(save);
    await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
    expect(onSave).toHaveBeenCalledWith(
      expect.objectContaining({ family: "ipv4", sources: ["198.51.100.0/24"] }),
    );
  });

  it("suggests host interfaces for the rule and the forward, and keeps a typed one", async () => {
    vi.stubGlobal("fetch", async (input: Request) => {
      const items = input.url.includes("/system/interfaces")
        ? [
            {
              name: "eth0",
              kind: "physical",
              up: true,
              addresses: [{ address: "192.0.2.10", family: "ipv4" }],
            },
            {
              name: "tailscale0",
              kind: "tailscale",
              up: true,
              addresses: [{ address: "100.64.0.2", family: "ipv4" }],
            },
            { name: "wg0", kind: "wireguard", up: false, addresses: [] },
          ]
        : [];
      return new Response(JSON.stringify({ items }), {
        headers: { "Content-Type": "application/json" },
      });
    });
    for (const [name, Sheet, id] of [
      ["rule", RuleSheet, "fw-iface"],
      ["forward", ForwardSheet, "fwd-iface"],
    ] as const) {
      const onSave = vi.fn();
      await using screen = await render(
        <Harness surface={(p) => <Sheet {...p} onSave={onSave} />} />,
      );
      await userEvent.click(screen.getByRole("button", { name: "Open" }));
      const input = page.getByRole("dialog").element().querySelector<HTMLInputElement>(`#${id}`)!;
      await userEvent.click(input);
      await expect
        .poll(() =>
          page
            .getByRole("option")
            .elements()
            .map((o) => o.textContent),
        )
        .toEqual(["eth0192.0.2.10", "tailscale0Tailscale · 100.64.0.2", "wg0WireGuard · down"]);
      await userEvent.fill(input, "tail");
      await userEvent.click(page.getByRole("option", { name: /tailscale0/ }));
      expect(input.value, name).toBe("tailscale0");
      await userEvent.fill(input, "wg9");
      expect(input.value, `${name}: a typed interface that is not up yet`).toBe("wg9");
      const dialog = page.getByRole("dialog").element();
      if (name === "rule")
        await userEvent.fill(page.getByLabelText(tx("firewall.rule.ports")), "8080");
      else {
        await userEvent.fill(dialog.querySelector<HTMLInputElement>("#fwd-port")!, "8080");
        await userEvent.fill(dialog.querySelector<HTMLInputElement>("#fwd-target-port")!, "9090");
      }
      await userEvent.click(
        dialog.querySelector<HTMLButtonElement>("[data-slot=sheet-footer] button[type=submit]")!,
      );
      await expect.element(page.getByRole("dialog")).not.toBeInTheDocument();
      expect(onSave, name).toHaveBeenCalledWith(expect.objectContaining({ iface: "wg9" }));
    }
  });
});
