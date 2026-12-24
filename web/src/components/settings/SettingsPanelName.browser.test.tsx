import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { act, render } from "../../../test/render";
import { LOCAL_NODE, setCurrentNode } from "@/composables/node";
import SettingsPanelName from "./SettingsPanelName";

let name: string;
let sent: { name: string; node: string | null }[];
let fail: string;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": status === 200 ? "application/json" : "application/problem+json" },
  });
}

function node() {
  return { id: "local", name, remote: false, host: { hostname: "rosy-host" }, runtimes: [] };
}

beforeEach(() => {
  name = "fra";
  sent = [];
  fail = "";
  vi.stubGlobal("fetch", async (input: Request) => {
    if (input.url.includes("/nodes/local") && input.method === "PATCH") {
      const body = (await input.json()) as { name: string };
      sent.push({ name: body.name, node: input.headers.get("X-Ingrest-Node") });
      if (fail) {
        return respond(
          { status: 409, detail: fail, errors: [{ location: "body.name", message: fail }] },
          409,
        );
      }
      name = body.name.trim() || "local";
      return respond(node());
    }
    if (input.url.includes("/nodes/local")) return respond(node());
    if (input.url.includes("/nodes")) return respond({ items: [node()] });
    return respond({});
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
});

describe("panel name in settings", () => {
  it("follows each edit and save", async () => {
    await using screen = await render(<SettingsPanelName />);
    const input = () => screen.container.querySelector<HTMLInputElement>("#p-name")!;
    const save = () => screen.container.querySelector<HTMLButtonElement>("button[type=submit]")!;
    const cancel = () =>
      [...screen.container.querySelectorAll("button")].find((b) => b.textContent === "Cancel");
    await vi.waitFor(() => expect(input().value).toBe("fra"));
    expect(input().placeholder).toBe("rosy-host");
    expect(screen.container.textContent).toContain("(rosy-host)");
    const steps: [string, () => Promise<void>, { value: string; dirty: boolean; sent?: string }][] =
      [
        ["loaded", async () => {}, { value: "fra", dirty: false }],
        [
          "typed",
          async () => await userEvent.fill(input(), "edge-1"),
          { value: "edge-1", dirty: true },
        ],
        ["cancelled", async () => await userEvent.click(cancel()!), { value: "fra", dirty: false }],
        [
          "spaces only change",
          async () => await userEvent.fill(input(), " fra "),
          { value: " fra ", dirty: false },
        ],
        [
          "typed again",
          async () => await userEvent.fill(input(), "edge-1"),
          { value: "edge-1", dirty: true },
        ],
        [
          "saved",
          async () => await userEvent.click(save()),
          { value: "edge-1", dirty: false, sent: "edge-1" },
        ],
        ["cleared", async () => await userEvent.clear(input()), { value: "", dirty: true }],
        [
          "saved empty",
          async () => await userEvent.click(save()),
          { value: "", dirty: false, sent: "" },
        ],
        [
          "named back",
          async () => await userEvent.fill(input(), "fra"),
          { value: "fra", dirty: true },
        ],
        [
          "saved back",
          async () => await userEvent.click(save()),
          { value: "fra", dirty: false, sent: "fra" },
        ],
      ];
    for (const [step, run, want] of steps) {
      const before = sent.length;
      await run();
      await vi.waitFor(() => {
        expect(sent.length, step).toBe(before + (want.sent === undefined ? 0 : 1));
        expect(save().querySelector("[data-slot=spinner], .animate-spin"), step).toBeNull();
        expect(input().value, step).toBe(want.value);
        expect(save().disabled, step).toBe(!want.dirty);
        expect(!!cancel(), step).toBe(want.dirty);
      });
      if (want.sent !== undefined) {
        expect(sent.at(-1), step).toEqual({ name: want.sent, node: LOCAL_NODE });
      }
      expect(name, step).toBe(sent.at(-1)?.name.trim() || (sent.length ? "local" : "fra"));
    }
  });

  it("shows a rejected name and keeps the edit", async () => {
    await using screen = await render(<SettingsPanelName />);
    const input = () => screen.container.querySelector<HTMLInputElement>("#p-name")!;
    const save = () => screen.container.querySelector<HTMLButtonElement>("button[type=submit]")!;
    await vi.waitFor(() => expect(input().value).toBe("fra"));
    fail = "another node already has this name";
    await userEvent.fill(input(), "taken");
    await userEvent.click(save());
    await vi.waitFor(() => expect(screen.container.textContent).toContain(fail));
    expect(input().value).toBe("taken");
    await vi.waitFor(() => {
      expect(save().querySelector("[data-slot=spinner], .animate-spin")).toBeNull();
      expect(save().disabled).toBe(false);
    });
    fail = "";
    await userEvent.click(save());
    await vi.waitFor(() => {
      expect(save().querySelector("[data-slot=spinner], .animate-spin")).toBeNull();
      expect(save().disabled).toBe(true);
    });
    expect(screen.container.textContent).not.toContain("another node already has this name");
    expect(name).toBe("taken");
  });

  it("is hidden while another server is open", async () => {
    await act(() => setCurrentNode("n1"));
    await using screen = await render(<SettingsPanelName />);
    await new Promise((r) => setTimeout(r, 200));
    expect(screen.container.querySelector("#p-name")).toBeNull();
    expect(sent).toHaveLength(0);
  });
});
