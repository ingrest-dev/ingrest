import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { sudoDone, sudoOpen } from "@/composables/sudo";
import { render } from "../../test/render";
import ShieldPage from "./ShieldPage";

let mode = "off";
let attack = false;
let order = ["allow", "ban"];
let locked = true;
const puts: string[] = [];

function json(data: unknown) {
  return new Response(JSON.stringify(data), { headers: { "Content-Type": "application/json" } });
}

function state() {
  return {
    rules: order.map((id) => ({
      id,
      name: `${id} rule`,
      action: id === "ban" ? "block" : "allow",
      ban: id === "ban",
      conditions: [{ field: "path", op: "starts", values: ["/zz"] }],
    })),
    sites: [{ id: "s1", name: "shop", domain: "shop.test", enabled: true, mode }],
    presets: [],
    geoip: { country: true, asn: true },
    challenge: { bits: 17, ttl: 86400, attack_until: attack ? "2099-01-01T00:00:00Z" : undefined },
    waf: { available: false, sites: {}, exclusions: [] },
    fingerprints: false,
  };
}

beforeEach(() => {
  mode = "off";
  attack = false;
  order = ["allow", "ban"];
  locked = true;
  puts.length = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "PUT") {
      puts.push(path);
      if (locked) return Response.json({ status: 403, code: "sudo_required" }, { status: 403 });
      const body = await input.json();
      if (path === "/shield/sites/s1") mode = body.mode;
      if (path === "/shield/attack") attack = body.minutes > 0;
      return json({ changed: true, conflicts: [] });
    }
    if (path === "/shield") return json(state());
    if (path === "/shield/overview")
      return json({
        totals: { requests: 0, blocked: 0, limited: 0, logged: 0, challenged: 0, passed: 0 },
        rule_hits: [],
        buckets: [],
        banned: 0,
        autoban: { enabled: false },
      });
    return json({ items: [] });
  });
});
afterEach(() => vi.unstubAllGlobals());

function answers(...replies: boolean[]) {
  let asked = 0;
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    const ok = replies[asked++] ?? false;
    if (ok) locked = false;
    queueMicrotask(() => sudoDone(ok));
  });
  return { asked: () => asked, [Symbol.dispose]: stop };
}

it("asks for sudo to turn Shield on for a site and keeps the old mode when canceled", async () => {
  using sudo = answers(false, true);
  await using screen = await render(<ShieldPage />, { path: "/shield#sites" });
  const tab = (name: string) => screen.getByRole("tab", { name, exact: true });
  const on = () => tab("Rules").last();
  await expect.element(tab("Off")).toHaveAttribute("aria-selected", "true");
  await userEvent.click(on());
  await expect.poll(sudo.asked).toBe(1);
  await expect.element(tab("Off")).toHaveAttribute("aria-selected", "true");
  expect(mode).toBe("off");

  await userEvent.click(on());
  await expect.poll(() => mode).toBe("on");
  await expect.element(on()).toHaveAttribute("aria-selected", "true");
  expect(sudo.asked()).toBe(2);
});

it("asks for sudo to start attack mode", async () => {
  using sudo = answers(false, true);
  await using screen = await render(<ShieldPage />, { path: "/shield" });
  const start = screen.getByRole("button", { name: "Attack mode" });
  await userEvent.click(start);
  await expect.poll(sudo.asked).toBe(1);
  await expect.element(start).toBeEnabled();
  expect(attack).toBe(false);

  await userEvent.click(start);
  await expect.poll(() => attack).toBe(true);
  expect(sudo.asked()).toBe(2);
  expect(puts).toEqual(["/shield/attack", "/shield/attack", "/shield/attack"]);
});
