import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { ApiError } from "@/api/http";
import { updateSession } from "@/session";
import { crashBody, forgetSentCrashes, reportable, reportCrash, setCrashRoute } from "./crash";

let posts: { body: Record<string, string>; node: string | null }[] = [];

beforeEach(() => {
  posts = [];
  forgetSentCrashes();
  setCrashRoute(() => "/sites/$name");
  updateSession({ authenticated: true });
  vi.stubGlobal("fetch", async (input: Request) => {
    posts.push({ body: await input.json(), node: input.headers.get("X-Ingrest-Node") });
    return new Response(null, { status: 204 });
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
  updateSession({ authenticated: false });
});

function thrown(message: string) {
  try {
    throw new TypeError(message);
  } catch (e) {
    return e as Error;
  }
}

describe("UI crash reports", () => {
  it("skips API, network, stale chunk and noise errors", () => {
    expect(reportable(new ApiError({ status: 500 }))).toBe(false);
    expect(reportable(new TypeError("Failed to fetch"))).toBe(false);
    expect(reportable(new TypeError("Failed to fetch dynamically imported module: /a.js"))).toBe(
      false,
    );
    expect(reportable(new DOMException("aborted", "AbortError"))).toBe(false);
    expect(reportable("ResizeObserver loop completed with undelivered notifications.")).toBe(false);
    const ext = new Error("x");
    ext.stack = "Error: x\n    at chrome-extension://abc/content.js:1:1";
    expect(reportable(ext)).toBe(false);
    expect(reportable(thrown("x is undefined"))).toBe(true);
  });

  it("sends a report once per tab, to the local panel, without the origin", async () => {
    const err = thrown("x is undefined");
    err.stack = `TypeError: x is undefined\n    at f (${location.origin}/assets/index-abc.js:1:2)`;
    for (let i = 0; i < 3; i++) reportCrash(err, "\n    at SitesPage");
    await vi.waitFor(() => expect(posts).toHaveLength(1));
    const p = posts[0]!;
    expect(p.node).toBe("local");
    expect(p.body.route).toBe("/sites/$name");
    expect(p.body.message).toBe("TypeError: x is undefined");
    expect(p.body.stack).toContain("/assets/index-abc.js:1:2");
    expect(p.body.stack).not.toContain(location.origin);
    expect(p.body.stack).toContain("Component stack:\nat SitesPage");

    reportCrash(thrown("another"));
    await vi.waitFor(() => expect(posts).toHaveLength(2));
    for (let i = 0; i < 20; i++) reportCrash(thrown(`n${i}`));
    await new Promise((r) => setTimeout(r, 50));
    expect(posts).toHaveLength(10);
  });

  it("sends nothing when signed out", async () => {
    updateSession({ authenticated: false });
    reportCrash(thrown("before login"));
    await new Promise((r) => setTimeout(r, 50));
    expect(posts).toHaveLength(0);
  });

  it("reports values that JSON cannot encode", () => {
    const loop: Record<string, unknown> = { kind: "loop" };
    loop.self = loop;
    for (const value of [loop, { n: 1n }]) {
      expect(reportable(value)).toBe(true);
      expect(crashBody(value).message).toBe("[object Object]");
      expect(() => reportCrash(value)).not.toThrow();
    }
  });

  it("keeps the body inside the API limits", () => {
    const b = crashBody(new Error("m".repeat(5000)));
    expect(b.message.length).toBeLessThanOrEqual(4000);
    expect(b.stack.length).toBeLessThanOrEqual(12000);
  });
});
