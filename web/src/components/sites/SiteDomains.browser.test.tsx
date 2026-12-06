import { useState } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { HostInterface, Site } from "@/api/gen";
import { render } from "../../../test/render";
import { SiteEditorProvider, type SiteDraft } from "./editor";
import SiteDomains from "./SiteDomains";

const host: HostInterface[] = [
  {
    name: "eth0",
    kind: "physical",
    up: true,
    addresses: [
      { address: "192.0.2.10", family: "ipv4" },
      { address: "2001:db8::10", family: "ipv6" },
    ],
  },
  {
    name: "tailscale0",
    kind: "tailscale",
    up: true,
    addresses: [{ address: "100.64.0.2", family: "ipv4" }],
  },
];

let drafts: SiteDraft[] = [];

beforeEach(() => {
  drafts = [];
  vi.stubGlobal("fetch", async (input: Request) =>
    Response.json(input.url.includes("/system/interfaces") ? { items: host } : { items: [] }),
  );
});
afterEach(() => vi.unstubAllGlobals());

function Harness() {
  const [draft, setDraft] = useState<SiteDraft>({
    type: "proxy",
    enabled: true,
    spec: { domains: ["web.test"] },
  });
  return (
    <SiteEditorProvider
      value={{
        site: { id: "s1", name: "web" } as Site,
        draft,
        setDraft: (next) =>
          setDraft((prev) => {
            const d = typeof next === "function" ? next(prev) : next;
            drafts.push(d);
            return d;
          }),
        errors: {},
        certs: [],
        busy: false,
        confDirty: false,
        setConfDirty: () => {},
        remove: () => {},
        go: () => {},
      }}
    >
      <SiteDomains />
    </SiteEditorProvider>
  );
}

it("site access: addresses from the host or typed, private network, public, after each edit", async () => {
  await using screen = await render(<Harness />);
  const root = screen.container;
  const access = () => page.getByRole("combobox").last();
  const choose = async (label: RegExp) => {
    await userEvent.click(access());
    await userEvent.click(page.getByRole("option", { name: label }));
  };
  const checked = () =>
    [...root.querySelectorAll("[data-slot=listen-list] label")]
      .filter((l) => l.querySelector("[aria-checked=true]"))
      .map((l) => l.textContent);
  const steps: [string, () => Promise<unknown>, { listen?: string[]; private?: string }][] = [
    ["only these addresses", () => choose(/^Only these addresses/), { listen: [] }],
    [
      "eth0 v6",
      () => userEvent.click(page.getByText("2001:db8::10")),
      { listen: ["2001:db8::10"] },
    ],
    [
      "tailnet v4",
      () => userEvent.click(page.getByText("100.64.0.2")),
      { listen: ["2001:db8::10", "100.64.0.2"] },
    ],
    [
      "typed one",
      async () => {
        await userEvent.fill(page.getByRole("textbox", { name: "Add address" }), "203.0.113.9");
        await userEvent.keyboard("{Enter}");
      },
      { listen: ["2001:db8::10", "100.64.0.2", "203.0.113.9"] },
    ],
    [
      "drop eth0 v6",
      () => userEvent.click(page.getByText("2001:db8::10")),
      { listen: ["100.64.0.2", "203.0.113.9"] },
    ],
    ["private network", () => choose(/tailscale0/), { private: "tailscale0" }],
    ["addresses again start empty", () => choose(/^Only these addresses/), { listen: [] }],
    ["public", () => choose(/^Public/), {}],
  ];
  await expect.element(page.getByText("Public: all addresses")).toBeVisible();
  for (const [name, act, want] of steps) {
    await act();
    await vi.waitFor(() => expect(drafts.at(-1)?.spec.listen, name).toEqual(want.listen));
    const spec = drafts.at(-1)!.spec;
    expect(spec.private, name).toBe(want.private);
    expect(!!spec.private && !!spec.listen, `${name}: private and listen together`).toBe(false);
    const picker = root.querySelector("[data-slot=listen-picker]");
    expect(!!picker, `${name}: picker`).toBe(!!want.listen);
    if (want.listen) {
      expect(root.textContent, `${name}: no all row`).not.toContain("All addresses");
      expect(checked(), name).toEqual(want.listen);
    }
  }
});
