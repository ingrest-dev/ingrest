import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import OAuthConsentPage from "@/pages/OAuthConsentPage";

const ID = "01960000-0000-7000-8000-0000000000c1";

let calls: { path: string; body?: Record<string, unknown> }[] = [];

beforeEach(() => {
  calls = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "POST") {
      const text = await input.text();
      calls.push({ path, body: text ? (JSON.parse(text) as Record<string, unknown>) : undefined });
      return Response.json({ redirect: "#returned" });
    }
    if (path === `/oauth/requests/${ID}`)
      return Response.json({
        id: ID,
        client_name: "Agent",
        redirect_uri: "https://agent.test/callback",
      });
    return Response.json({}, { status: 404 });
  });
});
afterEach(() => vi.unstubAllGlobals());

type Step = "read" | "write" | "sudo" | "destructive";

async function consent(steps: Step[], allow = true) {
  await using screen = await render(<OAuthConsentPage />, { path: `/oauth/consent?request=${ID}` });
  const radio = (name: RegExp) => screen.getByRole("radio", { name });
  const toggle = (name: RegExp) => screen.getByRole("switch", { name });
  const shown = { sudo: false, destructive: false };
  await expect.element(radio(/Read-only/)).toBeChecked();
  let access: "read" | "write" = "read";
  for (const step of steps) {
    if (step === "read" || step === "write") {
      access = step;
      await userEvent.click(radio(step === "read" ? /Read-only/ : /Read and change/));
    } else {
      shown[step] = !shown[step];
      await userEvent.click(toggle(step === "sudo" ? /Protected operations/ : /Destructive tools/));
    }
    const switches = screen.getByRole("switch").elements();
    expect(switches).toHaveLength(access === "write" ? 2 : 0);
    if (access === "write") {
      await expect
        .element(toggle(/Protected operations/))
        .toHaveAttribute("aria-checked", String(shown.sudo));
      await expect
        .element(toggle(/Destructive tools/))
        .toHaveAttribute("aria-checked", String(shown.destructive));
    }
  }
  await userEvent.click(screen.getByRole("button", { name: allow ? "Allow" : "Deny" }));
  await expect.poll(() => calls.length).toBe(1);
  return { call: calls[0]!, access, shown };
}

it("sends no extra rights after switching back to read-only", async () => {
  const { call } = await consent(["write", "sudo", "destructive", "read"]);
  expect(call.path).toBe(`/oauth/requests/${ID}/approve`);
  expect(call.body).toEqual({ access: "read", destructive: false, sudo: false });
});

it("sends exactly the switches shown when access is write", async () => {
  for (const steps of [
    ["write"],
    ["write", "sudo"],
    ["write", "destructive", "read", "write"],
    ["write", "sudo", "destructive", "sudo"],
  ] as Step[][]) {
    calls = [];
    const { call, shown } = await consent(steps);
    expect(call.body, steps.join(" ")).toEqual({ access: "write", ...shown });
  }
});

it("deny sends no approval", async () => {
  const { call } = await consent(["write", "sudo", "destructive"], false);
  expect(call.path).toBe(`/oauth/requests/${ID}/deny`);
});
