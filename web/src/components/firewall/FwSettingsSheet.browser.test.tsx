import { expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { useEffect, useState } from "react";
import FwSettingsSheet from "@/components/firewall/FwSettingsSheet";
import type { FwSettings } from "@/components/firewall/fw";
import { render } from "../../../test/render";

const base: FwSettings = {
  enabled: true,
  policy: "drop",
  allow_ping: true,
  containers: true,
  ssh_rate: 0,
  drop_log: false,
  geo_block: [],
  exceptions: [],
  lists: [],
};

const state = { saved: base, open: true };

function Page({ error }: { error?: string }) {
  const [settings, setSettings] = useState(base);
  const [open, setOpen] = useState(true);
  useEffect(() => {
    Object.assign(state, { saved: settings, open });
  });
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        reopen
      </button>
      <FwSettingsSheet
        open={open}
        onOpenChange={setOpen}
        settings={settings}
        essentials={[]}
        dropLogError={settings.drop_log ? error : undefined}
        onSave={setSettings}
      />
    </>
  );
}

const busy = () =>
  [...document.querySelectorAll("[role=alert]")].some((e) => e.textContent?.includes("busy"));

it("turns the drop log on and off and shows its error only while it is on", async () => {
  await using screen = await render(<Page error="bind group 4711: busy" />);
  const toggle = () => screen.getByRole("switch", { name: "Log dropped connections" });
  const save = () => screen.getByRole("button", { name: "Add to draft" });

  await expect.element(toggle()).toHaveAttribute("aria-checked", "false");
  expect(busy()).toBe(false);
  await userEvent.click(toggle());
  await expect.poll(busy).toBe(false);
  await userEvent.click(save());
  await expect.poll(() => state.saved.drop_log).toBe(true);
  expect(state.saved).toMatchObject({ ...base, drop_log: true });

  await userEvent.click(screen.getByRole("button", { name: "reopen" }));
  await expect.element(toggle()).toHaveAttribute("aria-checked", "true");
  await expect.poll(busy).toBe(true);
  await userEvent.click(toggle());
  await expect.poll(busy).toBe(false);
  await userEvent.click(save());
  await expect.poll(() => state.saved.drop_log).toBe(false);
  expect(state.saved).toEqual(base);
});
