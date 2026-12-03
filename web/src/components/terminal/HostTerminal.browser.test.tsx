import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import HostTerminal from "./HostTerminal";

let calls = 0;
beforeEach(() => {
  calls = 0;
  vi.stubGlobal("fetch", async () => {
    calls++;
    throw new TypeError("Failed to fetch");
  });
});
afterEach(() => vi.unstubAllGlobals());

it("shows a failed open at text-sm under the hint, every attempt", async () => {
  await using screen = await render(<HostTerminal host="web1" active />);
  const open = screen.getByRole("button", { name: "Confirm and open" });
  const hint = screen.getByText(/Confirm the second factor/);
  for (let round = 1; round <= 2; round++) {
    await open.click();
    await vi.waitFor(() => expect(calls).toBeGreaterThanOrEqual(round));
    const error = screen.getByText(/No connection to the panel/);
    await expect.element(error).toBeVisible();
    const size = (el: Element) => getComputedStyle(el).fontSize;
    expect([size(error.element()), size(hint.element())]).toEqual(["14px", "14px"]);
    await expect.element(open).toBeVisible();
  }
});
