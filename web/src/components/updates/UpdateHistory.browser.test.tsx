import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import UpdateHistory from "./UpdateHistory";

const entry = (id: string, result: string, error: string) => ({
  id,
  at: "2026-12-01T10:00:00Z",
  kind: "panel",
  object: "ingrest",
  from: "2.0.0",
  to: "1.0.0",
  result,
  error,
});

beforeEach(() => {
  vi.stubGlobal("fetch", async () => {
    const body = {
      items: [
        entry("e1", "rollback", "removed after the update and listed again: site web"),
        entry("e2", "fail", "checksum mismatch"),
      ],
      more: false,
    };
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
});
afterEach(() => vi.unstubAllGlobals());

it("shows a rollback note as a warning and a failed update as an error", async () => {
  await using screen = await render(<UpdateHistory />);
  const note = screen.getByText("removed after the update and listed again: site web");
  await expect.element(note).toHaveClass("text-warning-fg");
  await expect.element(note).not.toHaveClass("text-destructive-fg");
  await expect.element(screen.getByText("checksum mismatch")).toHaveClass("text-destructive-fg");
});
