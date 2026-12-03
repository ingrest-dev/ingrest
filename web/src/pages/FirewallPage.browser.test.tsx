import { afterEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { tx } from "@/i18n";
import { render } from "../../test/render";
import FirewallPage from "./FirewallPage";

const json = (body: unknown) =>
  new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });

afterEach(() => vi.unstubAllGlobals());

type Rule = { ports: string; id?: string };

it("drops a dry run that the draft outgrew and applies only what was reviewed", async () => {
  let rules: Rule[] = [];
  const puts: { dryRun: boolean; ports: string[] }[] = [];
  let release = () => {};
  let gets = 0;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (path === "/firewall" && input.method === "PUT") {
      const dryRun = url.searchParams.get("dry_run") === "true";
      const body = (await input.json()) as { rules: Rule[] };
      puts.push({ dryRun, ports: body.rules.map((r) => r.ports) });
      if (dryRun && puts.length === 1) await new Promise<void>((r) => (release = r));
      else rules = body.rules.map((r, i) => ({ ...r, id: `rule-${i}` }));
      return json({ changed: true, diff: "+tcp dport 8080 accept\n", dry_run: dryRun });
    }
    if (path === "/firewall") {
      gets++;
      return json({
        config: {
          enabled: true,
          policy: "drop",
          allow_ping: true,
          ssh_rate: 0,
          containers: true,
          rules,
        },
        essentials: [{ protocol: "tcp", port: 22, reason: "ssh" }],
        system: [],
        active: true,
        available: true,
        trusted_bots: { url: "", needed: false, entries: 0 },
      });
    }
    return json({ items: [] });
  });
  await using screen = await render(<FirewallPage />, { path: "/firewall#inbound" });
  const draft = (ports: string) =>
    document.querySelector("main, body")?.textContent?.includes(ports) ?? false;
  async function addRule(ports: string) {
    await screen.getByRole("button", { name: tx("firewall.rule.add") }).click();
    await userEvent.fill(page.getByLabelText(tx("firewall.rule.ports")), ports);
    await page.getByRole("button", { name: tx("firewall.rule.toDraft") }).click();
    await expect.poll(() => document.querySelector("[data-slot=sheet-content]")).toBeNull();
    await expect.poll(() => draft(ports)).toBe(true);
  }

  const checkApply = () => screen.getByRole("button", { name: tx("common.checkApply") });
  const dialog = () => document.querySelector("[role=dialog]");
  await addRule("8080");
  await checkApply().click();
  await expect.poll(() => puts.length).toBe(1);
  await addRule("9090");
  release();
  await expect.element(checkApply()).toBeEnabled();
  expect(dialog()).toBeNull();

  await checkApply().click();
  await expect.poll(() => dialog()?.textContent).toContain("8080");
  const before = gets;
  await page.getByRole("button", { name: tx("firewall.review.apply") }).click();
  await expect.poll(dialog).toBeNull();
  expect(puts).toEqual([
    { dryRun: true, ports: ["8080"] },
    { dryRun: true, ports: ["8080", "9090"] },
    { dryRun: false, ports: ["8080", "9090"] },
  ]);
  await expect.poll(() => gets).toBeGreaterThan(before);
  await expect.element(checkApply()).not.toBeInTheDocument();
  expect(draft("8080") && draft("9090")).toBe(true);
});
