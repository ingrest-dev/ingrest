import { describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { Toaster } from "@/components/ui/toast";
import { render } from "../../test/render";
import { copyText, notifyCheck } from "./feedback";

function deferred<T>() {
  let resolve!: (v: T) => void;
  let reject!: (e: unknown) => void;
  const promise = new Promise<T>((yes, no) => {
    resolve = yes;
    reject = no;
  });
  return { promise, resolve, reject };
}

describe("notifyCheck", () => {
  it("turns the loading toast into the result", async () => {
    await using _screen = await render(<Toaster />);
    const run = deferred<{ ok: boolean }>();
    const done = notifyCheck(run.promise, "Checking Decision…", (r) =>
      r.ok
        ? { ok: true, title: "Decision", description: "Answered in 314 ms" }
        : { ok: false, title: "x" },
    );
    await expect.element(page.getByText("Checking Decision…")).toBeVisible();
    run.resolve({ ok: true });
    await done;
    await expect.element(page.getByText("Answered in 314 ms")).toBeVisible();
    await expect.element(page.getByText("Checking Decision…")).not.toBeInTheDocument();
  });

  it("shows a failed check as an error", async () => {
    await using _screen = await render(<Toaster />);
    await notifyCheck(Promise.resolve({ ok: false }), "Checking Fail…", () => ({
      ok: false,
      title: "Fail: provider did not answer",
    }));
    await expect.element(page.getByText("Fail: provider did not answer")).toBeVisible();
  });

  it("drops the toast when sudo is canceled", async () => {
    await using _screen = await render(<Toaster />);
    const run = deferred<{ ok: boolean }>();
    const done = notifyCheck(run.promise, "Checking Sudo…", () => ({ ok: true, title: "y" }));
    await expect.element(page.getByText("Checking Sudo…")).toBeVisible();
    run.reject(new Error("sudo canceled"));
    await done;
    await expect.element(page.getByText("Checking Sudo…")).not.toBeInTheDocument();
  });
});

describe("copyText", () => {
  it("says so when the browser refuses the clipboard", async () => {
    await using _screen = await render(<Toaster />);
    const spy = vi
      .spyOn(navigator.clipboard, "writeText")
      .mockRejectedValue(new DOMException("denied", "NotAllowedError"));
    try {
      await copyText("secret");
      await expect.element(page.getByText("Could not copy", { exact: false })).toBeVisible();
      await expect.element(page.getByText("Copied", { exact: true })).not.toBeInTheDocument();
    } finally {
      spy.mockRestore();
    }
  });
});
