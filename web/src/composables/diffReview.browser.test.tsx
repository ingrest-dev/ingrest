import { useState } from "react";
import { beforeEach, expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import DiffReviewDialog from "@/components/DiffReviewDialog";
import { Button } from "@/components/ui/button";
import { render } from "../../test/render";
import { useDiffReview } from "./diffReview";
import { clickStill } from "../../test/clickStill";

type Step = (dryRun: boolean) => Promise<string | null>;

let steps: Step[] = [];
let sent: string[] = [];
let appliedFails = false;

beforeEach(() => {
  steps = [];
  sent = [];
  appliedFails = false;
});

function Harness() {
  const [draft, setDraft] = useState(1);
  const [error, setError] = useState("");
  const [applied, setApplied] = useState(0);
  const send = (dryRun: boolean) => {
    const step = steps.shift();
    if (!step) throw new Error("unexpected request");
    return step(dryRun);
  };
  const flow = useDiffReview({
    check: async () => {
      setError("");
      const diff = await send(true);
      return diff === null ? null : { diff, draft };
    },
    apply: async (review) => {
      await send(false);
      sent.push(`v${review.draft}`);
    },
    applied: () => {
      setApplied((n) => n + 1);
      if (appliedFails) throw new Error("refresh failed");
    },
    failed: (e) => setError(e instanceof Error ? e.message : String(e)),
    matches: (review) => review.draft === draft,
  });
  return (
    <>
      <Button onClick={() => setDraft((n) => n + 1)}>Edit</Button>
      <Button disabled={!!flow.busy} onClick={() => void flow.check()}>
        Check
      </Button>
      <output aria-label="busy">{flow.busy || "idle"}</output>
      <output aria-label="error">{error}</output>
      <output aria-label="applied">{applied}</output>
      <DiffReviewDialog {...flow.dialog} title="Review" />
    </>
  );
}

const ok = (diff: string | null) => () => Promise.resolve(diff);
const fail = (message: string) => () => Promise.reject(new Error(message));
function held() {
  let release = () => {};
  const step: Step = () =>
    new Promise((resolve) => {
      release = () => resolve("");
    });
  return { step, release: () => release() };
}

async function renderHarness() {
  const screen = await render(<Harness />);
  const dialog = () => document.querySelector("[role=dialog]");
  const text = (label: string) => screen.getByLabelText(label).element().textContent;
  return {
    screen,
    dialog,
    text,
    check: () => clickStill(screen.getByRole("button", { name: "Check" })),
    apply: () => clickStill(screen.getByRole("button", { name: "Apply" })),
    edit: () => clickStill(screen.getByRole("button", { name: "Edit" })),
    settled: () => expect.poll(() => text("busy")).toBe("idle"),
    failCheck: async (message: string) => {
      steps.push(fail(message));
      await clickStill(screen.getByRole("button", { name: "Check" }));
      await expect.poll(() => text("busy")).toBe("idle");
      expect(text("error")).toBe(message);
    },
  };
}

it("keeps review, busy and errors consistent across checks without an apply", async () => {
  const h = await renderHarness();
  await using _screen = h.screen;

  steps.push(ok("-a\n+beta\n"));
  await h.check();
  await expect.poll(() => h.dialog()?.textContent).toContain("beta");
  await h.settled();
  await clickStill(h.screen.getByRole("button", { name: "Cancel" }));
  await expect.poll(h.dialog).toBeNull();
  expect(h.text("applied")).toBe("0");

  steps.push(ok(null));
  await h.check();
  await h.settled();
  expect(h.dialog()).toBeNull();
  expect(h.text("error")).toBe("");

  steps.push(fail("sudo canceled"));
  await h.check();
  await h.settled();
  expect(h.dialog()).toBeNull();
  expect(h.text("error")).toBe("");

  await h.failCheck("bad servers");
  expect(h.dialog()).toBeNull();
  expect(steps).toEqual([]);
});

it("keeps review, busy and errors consistent across apply attempts", async () => {
  const h = await renderHarness();
  await using _screen = h.screen;
  await h.failCheck("bad servers");

  await h.edit();
  steps.push(ok("-a\n+gamma\n"), fail("sudo canceled"));
  await h.check();
  await expect.poll(() => h.dialog()?.textContent).toContain("gamma");
  expect(h.text("error")).toBe("");
  await h.apply();
  await h.settled();
  expect(h.dialog()).not.toBeNull();
  expect(h.text("error")).toBe("");
  expect(h.text("applied")).toBe("0");

  const slow = held();
  steps.push(slow.step);
  await h.apply();
  await expect.poll(() => h.text("busy")).toBe("apply");
  await userEvent.keyboard("{Escape}");
  expect(h.dialog()).not.toBeNull();
  slow.release();
  await expect.poll(h.dialog).toBeNull();
  await h.settled();
  expect(h.text("applied")).toBe("1");
  expect(sent).toEqual(["v2"]);

  steps.push(ok("-a\n+delta\n"), fail("nft check failed"));
  await h.check();
  await expect.poll(() => h.dialog()?.textContent).toContain("delta");
  await h.apply();
  await expect.poll(h.dialog).toBeNull();
  await h.settled();
  expect(h.text("error")).toBe("nft check failed");
  expect(h.text("applied")).toBe("1");
  expect(steps).toEqual([]);
});

it("keeps review, busy and errors consistent when a check is outgrown or a refresh fails", async () => {
  const h = await renderHarness();
  await using _screen = h.screen;
  await h.failCheck("nft check failed");

  const outgrown = held();
  steps.push(outgrown.step);
  await h.check();
  await expect.poll(() => h.text("busy")).toBe("check");
  await h.edit();
  outgrown.release();
  await h.settled();
  expect(h.dialog()).toBeNull();
  expect(h.text("error")).toBe("");

  appliedFails = true;
  steps.push(ok("-a\n+omega\n"), ok(""));
  await h.check();
  await expect.poll(() => h.dialog()?.textContent).toContain("omega");
  expect(h.text("error")).toBe("");
  await h.apply();
  await expect.poll(h.dialog).toBeNull();
  await h.settled();
  expect(h.text("applied")).toBe("1");
  expect(h.text("error")).toBe("");
  expect(sent).toEqual(["v2"]);
  expect(steps).toEqual([]);
});
