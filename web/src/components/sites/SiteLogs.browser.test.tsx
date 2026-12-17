import { useState } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { Site } from "@/api/gen";
import { currentNode, LOCAL_NODE } from "@/composables/node";
import { render } from "../../../test/render";
import { SiteEditorProvider, type SiteDraft } from "./editor";
import SiteLogs from "./SiteLogs";

let drafts: SiteDraft[] = [];
let compat = "current";

beforeEach(() => {
  drafts = [];
  compat = "current";
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: Request) => {
      if (new URL(input.url).pathname.endsWith("/nodes"))
        return Response.json({ items: [{ id: "n1", name: "n1", compat, version: "0.2.4" }] });
      return Response.json({ lines: [], sources: [], matched: 0, to: "2026-12-16T10:00:00Z" });
    }),
  );
});
afterEach(() => {
  currentNode.set(LOCAL_NODE);
  vi.unstubAllGlobals();
});

function Harness({ initial }: { initial: SiteDraft }) {
  const [draft, setDraft] = useState<SiteDraft>(initial);
  return (
    <SiteEditorProvider
      value={{
        site: { id: "s1", name: "web", type: initial.type, spec: initial.spec } as Site,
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
      <SiteLogs />
    </SiteEditorProvider>
  );
}

const skipSwitch = () => page.getByRole("switch", { name: "Skip successful static files" });
const offSwitch = () => page.getByRole("switch", { name: "No access log" });
const logs = () => drafts.at(-1)?.spec.logs;

it("skip static: on, off with the log off, back, after each edit", async () => {
  await using _ = await render(
    <Harness initial={{ type: "static", enabled: true, spec: { domains: ["web.test"] } }} />,
  );
  await expect.element(skipSwitch()).not.toBeChecked();
  const steps: [string, () => Promise<unknown>, { skip?: true; off?: true }, boolean][] = [
    ["skip on", () => userEvent.click(skipSwitch()), { skip: true }, true],
    ["log off clears skip", () => userEvent.click(offSwitch()), { off: true }, false],
    ["log on again", () => userEvent.click(offSwitch()), {}, true],
    ["skip on again", () => userEvent.click(skipSwitch()), { skip: true }, true],
    ["skip off", () => userEvent.click(skipSwitch()), {}, true],
  ];
  for (const [step, act, want, shown] of steps) {
    await act();
    expect({ step, skip: logs()?.skip_static, off: logs()?.off }).toEqual({
      step,
      skip: want.skip,
      off: want.off,
    });
    if (shown)
      await expect.element(skipSwitch()).toHaveAttribute("aria-checked", String(!!want.skip));
    else await expect.element(skipSwitch()).not.toBeInTheDocument();
  }
});

it("skip static is not offered to redirect and custom sites", async () => {
  {
    await using _ = await render(
      <Harness
        initial={{
          type: "redirect",
          enabled: true,
          spec: { domains: ["web.test"], redirect: { url: "https://example.com" } },
        }}
      />,
    );
    await expect.element(offSwitch()).toBeInTheDocument();
    await expect.element(skipSwitch()).not.toBeInTheDocument();
  }
  {
    await using _ = await render(
      <Harness
        initial={{
          type: "static",
          enabled: true,
          spec: { domains: ["web.test"], custom: "server {}" },
        }}
      />,
    );
    await expect.element(offSwitch()).toBeInTheDocument();
    await expect.element(skipSwitch()).not.toBeInTheDocument();
  }
});

it("skip static is hidden on a node one API level behind unless already on", async () => {
  compat = "behind";
  currentNode.set("n1");
  {
    await using _ = await render(
      <Harness initial={{ type: "static", enabled: true, spec: { domains: ["web.test"] } }} />,
    );
    await expect.element(offSwitch()).toBeInTheDocument();
    await vi.waitFor(() => expect(fetchedNodes()).toBe(true));
    await expect.element(skipSwitch()).not.toBeInTheDocument();
  }
  {
    await using _ = await render(
      <Harness
        initial={{
          type: "static",
          enabled: true,
          spec: { domains: ["web.test"], logs: { skip_static: true } },
        }}
      />,
    );
    await expect.element(skipSwitch()).toBeChecked();
    await userEvent.click(skipSwitch());
    expect(logs()?.skip_static).toBeUndefined();
  }
});

function fetchedNodes() {
  return vi
    .mocked(fetch)
    .mock.calls.some(([r]) => new URL((r as Request).url).pathname.endsWith("/nodes"));
}
