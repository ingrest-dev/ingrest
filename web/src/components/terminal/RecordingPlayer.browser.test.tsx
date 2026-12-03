import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { useState } from "react";
import type { Recording } from "@/api/gen";
import { render } from "../../../test/render";
import RecordingPlayer from "./RecordingPlayer";

const recording: Recording = {
  id: "0199a0e0-0000-7000-8000-000000000001",
  actor: "admin",
  target: "host",
  kind: "host",
  shell: "bash",
  cols: 80,
  rows: 24,
  duration: 0.2,
  size: 64,
  started_at: "2026-11-12T10:00:00Z",
  truncated: false,
};
const cast = [
  JSON.stringify({ version: 2, width: 80, height: 24 }),
  JSON.stringify([0.05, "o", "hello from the cast\r\n"]),
  JSON.stringify([0.1, "o", "done\r\n"]),
].join("\n");

function Host() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        play
      </button>
      <RecordingPlayer open={open} onOpenChange={setOpen} recording={recording} />
    </>
  );
}

const sheet = () => document.querySelector<HTMLElement>("[data-slot=sheet-content]");
const rows = () => sheet()?.querySelector(".xterm-rows")?.textContent ?? "";

beforeEach(() => {
  vi.stubGlobal(
    "fetch",
    async () => new Response(cast, { headers: { "Content-Type": "text/plain" } }),
  );
});
afterEach(() => {
  vi.unstubAllGlobals();
});

describe("RecordingPlayer", () => {
  for (const width of [1440, 400])
    it(`plays a recording in a sheet and replays after reopening (${width})`, async () => {
      await page.viewport(width, 860);
      await using screen = await render(<Host />);
      for (let round = 0; round < 2; round++) {
        await screen.getByRole("button", { name: "play", exact: true }).click();
        await expect.poll(rows, { timeout: 5000 }).toContain("hello from the cast");
        expect(document.querySelector("[data-slot=dialog-content]")).toBeNull();
        expect(sheet()!.textContent).toContain("admin · host");
        await page.getByRole("button", { name: "Close" }).first().click();
        await expect.poll(() => !!sheet()).toBe(false);
      }
    });
});
