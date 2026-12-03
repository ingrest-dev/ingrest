import { useState } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { Button } from "@/components/ui/button";
import { render } from "../../test/render";
import JobDialog from "./JobDialog";

afterEach(() => {
  vi.unstubAllGlobals();
});

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

function Harness({ onFinished }: { onFinished: (status: string) => void }) {
  const [job, setJob] = useState({ open: false, id: "" });
  return (
    <>
      <Button onClick={() => setJob({ open: true, id: "job-a" })}>Run A</Button>
      <Button onClick={() => setJob({ open: true, id: "job-b" })}>Run B</Button>
      <JobDialog
        open={job.open}
        onOpenChange={(v) => setJob((j) => ({ ...j, open: v }))}
        title="Cleaning up"
        hint="You can close this window"
        jobId={job.id}
        onFinished={onFinished}
      />
    </>
  );
}

it("shows the job, reports its end once and closes from the footer", async () => {
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname;
    const id = path.split("/")[path.split("/").indexOf("jobs") + 1];
    if (path.endsWith("/logs")) return json({ items: [] });
    return json({
      id,
      kind: "disk.cleanup",
      status: "succeeded",
      created_at: new Date().toISOString(),
    });
  });
  const finished: string[] = [];
  await using screen = await render(<Harness onFinished={(s) => finished.push(s)} />);
  const dialog = () => document.querySelector<HTMLElement>("[role=dialog]");

  await screen.getByRole("button", { name: "Run A" }).click();
  await expect.poll(() => dialog()?.textContent).toContain("You can close this window");
  await expect.poll(() => finished).toEqual(["succeeded"]);

  await screen.getByRole("button", { name: "Close", exact: true }).first().click();
  await expect.poll(() => dialog()).toBeNull();
  expect(finished).toEqual(["succeeded"]);

  await screen.getByRole("button", { name: "Run B" }).click();
  await expect.poll(() => finished).toEqual(["succeeded", "succeeded"]);
  await screen.getByRole("button", { name: "Close", exact: true }).first().click();
  await expect.poll(() => dialog()).toBeNull();
});
