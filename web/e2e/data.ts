import type { Page } from "@playwright/test";

export type Mode = "real" | "empty" | "long";

const kept = /\/api\/v1\/(auth|account|session|setup|nodes|system\/info)/;
const longKeys = new Set([
  "name",
  "domain",
  "title",
  "image",
  "path",
  "message",
  "description",
  "file",
  "host",
  "url",
  "error",
  "label",
  "comment",
]);
const filler = "averyveryveryveryveryveryveryverylongvaluewithoutanyspacesatall".repeat(3);

function reshape(value: unknown, mode: Mode, key = ""): unknown {
  if (Array.isArray(value)) return mode === "empty" ? [] : value.map((item) => reshape(item, mode));
  if (value && typeof value === "object") {
    return Object.fromEntries(
      Object.entries(value).map(([name, item]) => [name, reshape(item, mode, name)]),
    );
  }
  if (mode === "long" && typeof value === "string" && value && longKeys.has(key))
    return `${value}-${filler}`;
  return value;
}

export async function intercept(page: Page, mode: Mode, blocked: string[]) {
  await page.route("**/*", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (
      url.origin !==
      new URL(page.url() === "about:blank" ? process.env.INGREST_URL! : page.url()).origin
    )
      return route.abort();
    if (request.method() !== "GET" && request.method() !== "HEAD") {
      blocked.push(`${request.method()} ${url.pathname}`);
      return route.abort();
    }
    if (mode === "real" || !url.pathname.startsWith("/api/v1/") || kept.test(url.pathname))
      return route.continue();
    try {
      const response = await route.fetch();
      if (!(response.headers()["content-type"] ?? "").includes("json"))
        return await route.fulfill({ response });
      return await route.fulfill({ response, json: reshape(await response.json(), mode) });
    } catch {
      return route.abort().catch(() => undefined);
    }
  });
}
