import { useState } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { Upstream } from "@/api/gen";
import { render } from "../../../test/render";
import UpstreamEditor from "./UpstreamEditor";

let values: Upstream[] = [];

beforeEach(() => {
  values = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => Response.json({ items: [] })),
  );
});
afterEach(() => vi.unstubAllGlobals());

function Harness({ initial, fastcgi }: { initial: Upstream; fastcgi?: boolean }) {
  const [value, setValue] = useState(initial);
  return (
    <UpstreamEditor
      siteName="web"
      fastcgi={fastcgi}
      value={value}
      onValueChange={(v) => {
        values.push(v);
        setValue(v);
      }}
    />
  );
}

const field = () => page.getByRole("spinbutton", { name: "Idle connections per worker" });
const reuse = () => page.getByRole("switch", { name: "Reuse connections" });
const last = () => {
  const v = values.at(-1);
  return { keepalive: v?.keepalive, off: v?.keepalive_off };
};

it("FastCGI: the number alone turns reuse on, after each edit", async () => {
  await using _ = await render(
    <Harness
      fastcgi
      initial={{ name: "php", servers: [{ address: "127.0.0.1:9000" }], keepalive_off: true }}
    />,
  );
  await expect.element(field()).toHaveValue(null);
  expect(field().element().getAttribute("placeholder")).toBeNull();
  await expect.element(reuse()).not.toBeInTheDocument();
  await expect
    .element(
      page.getByText("PHP-FPM connections are reused only with a number here", { exact: false }),
    )
    .toBeVisible();
  const steps: [string, () => Promise<unknown>, { keepalive?: number; off?: true }][] = [
    ["type 4 over a stored off", () => userEvent.fill(field(), "4"), { keepalive: 4 }],
    ["clear", () => userEvent.clear(field()), {}],
    ["type 8", () => userEvent.fill(field(), "8"), { keepalive: 8 }],
  ];
  for (const [step, act, want] of steps) {
    await act();
    expect({ step, ...last() }).toEqual({ step, keepalive: want.keepalive, off: want.off });
    await expect.element(field()).toHaveValue(want.keepalive ?? null);
    await expect.element(reuse()).not.toBeInTheDocument();
  }
});

it("HTTP upstreams keep the switch and the default of 32", async () => {
  await using _ = await render(
    <Harness initial={{ name: "app", servers: [{ address: "127.0.0.1:8080" }] }} />,
  );
  expect(field().element().getAttribute("placeholder")).toBe("32");
  await expect.element(reuse()).toBeChecked();
  await userEvent.click(reuse());
  expect(last()).toEqual({ keepalive: undefined, off: true });
  await expect.element(field()).not.toBeInTheDocument();
  await userEvent.click(reuse());
  expect(last()).toEqual({ keepalive: undefined, off: undefined });
  await userEvent.fill(field(), "16");
  expect(last()).toEqual({ keepalive: 16, off: undefined });
});
