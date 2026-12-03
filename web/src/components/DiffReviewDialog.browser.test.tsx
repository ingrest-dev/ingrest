import { useState } from "react";
import { expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { Button } from "@/components/ui/button";
import { render } from "../../test/render";
import DiffReviewDialog from "./DiffReviewDialog";

function Harness({ apply, requireDiff }: { apply: () => Promise<void>; requireDiff?: boolean }) {
  const [review, setReview] = useState<{ diff: string; notes: string[] } | null>(null);
  const [busy, setBusy] = useState(false);
  const [applied, setApplied] = useState(0);
  return (
    <>
      <Button onClick={() => setReview({ diff: "-a\n+b\n", notes: ["Reload needed"] })}>
        Check
      </Button>
      <Button onClick={() => setReview({ diff: "", notes: [] })}>Check empty</Button>
      <output aria-label="applied">{applied}</output>
      <DiffReviewDialog
        open={!!review}
        onOpenChange={(v) => {
          if (!v) setReview(null);
        }}
        title="Review changes"
        hint="Check the diff"
        diff={review?.diff}
        notes={review?.notes}
        busy={busy}
        requireDiff={requireDiff}
        onConfirm={() => {
          setBusy(true);
          void apply().then(() => {
            setBusy(false);
            setApplied((n) => n + 1);
            setReview(null);
          });
        }}
      />
    </>
  );
}

it("keeps the review open while applying and closes it once applied", async () => {
  let finish = () => {};
  const apply = () =>
    new Promise<void>((resolve) => {
      finish = resolve;
    });
  await using screen = await render(<Harness apply={apply} />);
  const dialog = () => document.querySelector("[role=dialog]");

  await screen.getByRole("button", { name: "Check", exact: true }).click();
  await expect.poll(() => dialog()?.textContent).toContain("Reload needed");
  expect(dialog()?.textContent).toContain("Check the diff");

  await screen.getByRole("button", { name: "Apply" }).click();
  const cancel = screen.getByRole("button", { name: "Cancel" });
  await expect.poll(() => cancel.element().hasAttribute("disabled")).toBe(true);
  await userEvent.keyboard("{Escape}");
  expect(dialog()).not.toBeNull();
  expect(screen.getByLabelText("applied").element().textContent).toBe("0");

  finish();
  await expect.poll(() => dialog()).toBeNull();
  expect(screen.getByLabelText("applied").element().textContent).toBe("1");

  await screen.getByRole("button", { name: "Check", exact: true }).click();
  await expect.poll(() => dialog()).not.toBeNull();
  await screen.getByRole("button", { name: "Cancel" }).click();
  await expect.poll(() => dialog()).toBeNull();
  expect(screen.getByLabelText("applied").element().textContent).toBe("1");
});

it("blocks Apply on an empty diff only when the change needs one", async () => {
  await using strict = await render(<Harness apply={() => Promise.resolve()} requireDiff />);
  await strict.getByRole("button", { name: "Check empty" }).click();
  const apply = strict.getByRole("button", { name: "Apply" });
  await expect.poll(() => apply.element().hasAttribute("disabled")).toBe(true);
  expect(document.querySelector("[role=dialog]")?.textContent).toContain(
    "No configuration changes.",
  );
  await strict.getByRole("button", { name: "Cancel" }).click();
  await expect.poll(() => document.querySelector("[role=dialog]")).toBeNull();
  await strict.getByRole("button", { name: "Check", exact: true }).click();
  await expect
    .poll(() => strict.getByRole("button", { name: "Apply" }).element().hasAttribute("disabled"))
    .toBe(false);
});
