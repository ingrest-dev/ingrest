import { afterEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { useState } from "react";
import type { Grant } from "@/api/gen";
import { LOCAL_NODE, NODE_HEADER, setCurrentNode } from "@/composables/node";
import en from "@/locales/en";
import { render } from "../../../test/render";
import GrantSourcesSheet from "./GrantSourcesSheet";

const grant: Grant = {
  id: "0193c7a0-0000-7000-8000-000000000001",
  client_name: "Codex",
  actor: "admin",
  scopes: ["*"],
  created_at: "2026-12-01T10:00:00Z",
  refreshed_at: "2026-12-09T10:00:00Z",
  expires_at: "2027-01-08T10:00:00Z",
  sources: ["198.51.100.0/24"],
  blocked_sources: [],
};

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

function Host({ initial }: { initial: Grant }) {
  const [open, setOpen] = useState<Grant | null>(initial);
  return (
    <>
      <span data-testid="state">{open ? "open" : "closed"}</span>
      <GrantSourcesSheet grant={open} onOpenChange={(v) => !v && setOpen(null)} />
    </>
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
});

describe("OAuth connection sources", () => {
  it("saves both lists, shows a refusal and keeps the edits", async () => {
    const sent: unknown[] = [];
    let refuse = true;
    vi.stubGlobal("fetch", async (input: Request) => {
      if (input.method === "PUT") {
        sent.push(await input.json());
        if (refuse) {
          refuse = false;
          return respond(
            { status: 400, title: "Bad Request", detail: "invalid sources: sources: bad entry" },
            400,
          );
        }
        return respond({ ...grant, sources: [], blocked_sources: ["@country:XA"] });
      }
      if (input.url.endsWith("/geoip"))
        return respond({
          databases: [
            { name: "asn", present: true },
            { name: "country", present: false },
          ],
        });
      return respond({});
    });
    await using screen = await render(<Host initial={grant} />);
    await expect
      .element(page.getByRole("heading", { name: "Where Codex may connect from" }))
      .toBeVisible();
    const allowed = page.getByRole("combobox", { name: en.apiPage.sources.allowed });
    const blocked = page.getByRole("combobox", { name: en.apiPage.sources.blocked });
    await expect.element(page.getByText("198.51.100.0/24")).toBeVisible();
    await blocked.fill("@country:XA");
    await userEvent.keyboard("{Enter}");
    await expect.element(page.getByText(en.apiPage.sources.geoMissing)).toBeVisible();
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await expect.poll(() => sent.length).toBe(1);
    expect(sent[0]).toEqual({ sources: ["198.51.100.0/24"], blocked_sources: ["@country:XA"] });
    await expect.element(page.getByText(/bad entry/)).toBeVisible();
    await expect.element(screen.getByTestId("state")).toHaveTextContent("open");
    await userEvent.click(page.getByRole("button", { name: "198.51.100.0/24", exact: true }));
    await allowed.click();
    await userEvent.click(page.getByRole("button", { name: "Save" }));
    await expect.poll(() => sent.length).toBe(2);
    expect(sent[1]).toEqual({ sources: [], blocked_sources: ["@country:XA"] });
    await expect.element(screen.getByTestId("state")).toHaveTextContent("closed");
  });

  it("takes firewall lists and GeoIP from the controller while a node is open", async () => {
    setCurrentNode("0193c7a0-0000-7000-8000-0000000000bb");
    const nodes: Record<string, string | null> = {};
    vi.stubGlobal("fetch", async (input: Request) => {
      const path = new URL(input.url).pathname.replace(/^.*\/api\/v1/, "");
      nodes[path] = input.headers.get(NODE_HEADER);
      if (path === "/firewall")
        return respond({
          config: {
            lists: [
              {
                id: "0193c7a0-0000-7000-8000-0000000000aa",
                name: "Office",
                entries: [],
                kind: "custom",
              },
            ],
          },
        });
      if (path === "/geoip") return respond({ databases: [{ name: "country", present: true }] });
      return respond({});
    });
    await using _ = await render(
      <Host
        initial={{
          ...grant,
          sources: ["@list:0193c7a0-0000-7000-8000-0000000000aa", "@country:XA"],
        }}
      />,
    );
    await expect.element(page.getByText("Office")).toBeVisible();
    await expect.poll(() => nodes["/geoip"]).toBe(LOCAL_NODE);
    expect(nodes["/firewall"]).toBe(LOCAL_NODE);
    expect(nodes["/panel/access"]).toBe(LOCAL_NODE);
  });
});
