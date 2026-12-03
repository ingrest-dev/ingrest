import { expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { useState } from "react";
import type { Site, VulnPolicy } from "@/api/gen";
import { Button } from "@/components/ui/button";
import { tx } from "@/i18n";
import { render } from "../../../test/render";
import PolicySheet from "./PolicySheet";
import { emptyPolicy } from "./vulns";

const sites = [
  { id: "s1", name: "shop" },
  { id: "s2", name: "blog" },
  { id: "s3", name: "docs" },
] as Site[];

function chips() {
  return [...page.getByRole("dialog").element().querySelectorAll("[data-slot=combobox-chip]")].map(
    (c) => c.textContent,
  );
}

it("edits policy sites in the search field and saves the ids", async () => {
  const saved: VulnPolicy[] = [];
  const policy = { ...emptyPolicy(), name: "web", sites: ["s2", "gone"] };
  function Harness() {
    const [open, setOpen] = useState(false);
    return (
      <>
        <Button onClick={() => setOpen(true)}>Open</Button>
        <PolicySheet
          policy={policy}
          sites={sites}
          open={open}
          onOpenChange={setOpen}
          onSave={(p) => saved.push(p)}
        />
      </>
    );
  }
  await using screen = await render(<Harness />);
  await userEvent.click(screen.getByRole("button", { name: "Open" }));
  const input = page.getByLabelText(tx("vulns.policy.sites"));
  await expect.poll(chips).toEqual(["blog", "gone"]);
  await userEvent.click(
    page.getByRole("button", { name: tx("common.removeItem", { name: "gone" }) }),
  );
  await expect.poll(chips).toEqual(["blog"]);
  await userEvent.click(input);
  await userEvent.fill(input, "sh");
  await userEvent.click(page.getByRole("option", { name: "shop" }));
  await expect.poll(chips).toEqual(["blog", "shop"]);
  await userEvent.fill(input, "blog");
  await userEvent.click(page.getByRole("option", { name: "blog" }));
  await expect.poll(chips).toEqual(["shop"]);
  await userEvent.click(page.getByRole("button", { name: tx("common.save") }));
  await expect.poll(() => saved.length).toBe(1);
  expect(saved[0]!.sites).toEqual(["s1"]);
});
