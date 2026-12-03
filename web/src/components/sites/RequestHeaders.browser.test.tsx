import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { useState } from "react";
import type { Site } from "@/api/gen";
import { render } from "../../../test/render";
import { draftOf, SiteEditorProvider } from "./editor";
import RequestHeaders from "./RequestHeaders";

const site = {
  id: "s1",
  node_id: "local",
  name: "web",
  type: "proxy",
  enabled: true,
  spec: {
    domains: ["web.test"],
    upstreams: [{ name: "app", servers: [{ address: "127.0.0.1:8080" }] }],
    proxy: { upstream: "app" },
  },
  created_at: "2026-11-01T00:00:00Z",
  updated_at: "2026-11-01T00:00:00Z",
} as unknown as Site;

beforeEach(() => {
  vi.stubGlobal("fetch", async (input: Request) => {
    if (new URL(input.url).pathname.endsWith("/geoip")) {
      return Response.json({
        provider: "iplocation",
        auto_update: true,
        account_id: "",
        has_license_key: false,
        databases: [
          { name: "country", present: false, size: 0 },
          { name: "asn", present: true, size: 10 },
        ],
      });
    }
    return Response.json({}, { status: 404 });
  });
});

afterEach(() => vi.unstubAllGlobals());

function Host() {
  const [draft, setDraft] = useState(draftOf(site));
  return (
    <SiteEditorProvider
      value={{
        site,
        draft,
        setDraft,
        errors: {},
        certs: [],
        busy: false,
        confDirty: false,
        setConfDirty: () => {},
        remove: () => {},
        go: () => {},
      }}
    >
      <RequestHeaders />
      <output data-testid="spec">{JSON.stringify(draft.spec.request_headers ?? null)}</output>
    </SiteEditorProvider>
  );
}

it("turns headers on, renames them and keeps the order after each edit", async () => {
  await using screen = await render(<Host />);
  const spec = screen.getByTestId("spec");
  const state = () => JSON.parse(spec.element().textContent ?? "null");
  const alert = () => screen.container.querySelector("[role=alert], [data-slot=alert]");

  await screen.getByRole("switch", { name: /ASN organization/ }).click();
  await expect.poll(state).toEqual([{ kind: "asn_org" }]);
  expect(alert()).toBeNull();

  await screen.getByRole("switch", { name: /Request id/ }).click();
  await expect.poll(state).toEqual([{ kind: "request_id" }, { kind: "asn_org" }]);

  const name = screen.getByRole("textbox", { name: "Request id header name" });
  await name.fill("X-Trace-Id");
  await expect
    .poll(state)
    .toEqual([{ kind: "request_id", name: "X-Trace-Id" }, { kind: "asn_org" }]);
  await name.fill("");
  await expect.poll(state).toEqual([{ kind: "request_id" }, { kind: "asn_org" }]);

  await screen.getByRole("switch", { name: /Country/ }).click();
  await expect
    .poll(state)
    .toEqual([{ kind: "request_id" }, { kind: "country" }, { kind: "asn_org" }]);
  await expect.poll(alert).not.toBeNull();

  await screen.getByRole("switch", { name: /Country/ }).click();
  await screen.getByRole("switch", { name: /Request id/ }).click();
  await expect.poll(state).toEqual([{ kind: "asn_org" }]);
  expect(alert()).toBeNull();

  await screen.getByRole("switch", { name: /ASN organization/ }).click();
  await expect.poll(state).toBeNull();
  expect(screen.container.querySelectorAll("input[type=text], input:not([type])").length).toBe(0);
});
