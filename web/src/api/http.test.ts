import { afterEach, expect, test, vi } from "vite-plus/test";
import { createOutboundRule, deleteOutboundRule, getAuthStatus } from "@/api/gen";
import { client } from "@/api/gen/client.gen";
import { ApiError, isNetworkError, setCsrfToken } from "@/api/http";
import { isSudoCanceled, sudoDone, sudoOpen, withSudo } from "@/composables/sudo";
import { describeError } from "@/composables/feedback";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

client.setConfig({ baseUrl: "http://panel.test/api/v1" });

afterEach(() => {
  vi.unstubAllGlobals();
  setCsrfToken("");
});

async function failure(fetch: () => Promise<Response>) {
  vi.stubGlobal("fetch", vi.fn(fetch));
  return getAuthStatus().then(
    () => undefined,
    (err: unknown) => err,
  );
}

test("a dropped connection stays a network error with a readable message", async () => {
  const err = await failure(() => Promise.reject(new TypeError("Failed to fetch")));
  expect(isNetworkError(err)).toBe(true);
  expect(describeError(err)).toBe("No connection to the panel. Check the network and try again");
});

test("a problem body becomes an ApiError with its code", async () => {
  const err = await failure(async () =>
    Response.json({ status: 409, detail: "Taken", code: "conflict" }, { status: 409 }),
  );
  expect(err).toBeInstanceOf(ApiError);
  expect(err).toMatchObject({ status: 409, code: "conflict", message: "Taken" });
});

test("an HTML error page from a proxy keeps only its status", async () => {
  const err = await failure(async () => new Response("<html>Bad gateway</html>", { status: 502 }));
  expect(err).toBeInstanceOf(ApiError);
  expect((err as ApiError).problem).toEqual({ status: 502 });
  expect((err as ApiError).message).toBe("HTTP 502");
});

function sudoFlow(answer: boolean, denials = 1) {
  const seen: { method: string; body: string; csrf: string | null }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (req: Request) => {
      seen.push({
        method: req.method,
        body: await req.text(),
        csrf: req.headers.get("X-CSRF-Token"),
      });
      return seen.length <= denials
        ? Response.json({ status: 403, code: "sudo_required", detail: "confirm" }, { status: 403 })
        : new Response(null, { status: 204 });
    }),
  );
  const prompts = { count: 0 };
  const stop = sudoOpen.subscribe(() => {
    if (!sudoOpen.get()) return;
    prompts.count++;
    queueMicrotask(() => sudoDone(answer));
  });
  return { seen, stop, prompts };
}

test("a sudo_required answer opens the confirmation and repeats the same request", async () => {
  setCsrfToken("tok");
  const { seen, stop } = sudoFlow(true);
  await createOutboundRule({
    body: { name: "x", action: "block", domains: ["a.test"] } as never,
  }).finally(stop);
  expect(seen).toHaveLength(2);
  expect(seen[1]).toEqual(seen[0]);
  expect(seen[1].csrf).toBe("tok");
});

test("a canceled confirmation stops without a second request", async () => {
  const { seen, stop } = sudoFlow(false);
  const err = await deleteOutboundRule({ path: { id: "r1" } })
    .finally(stop)
    .then(
      () => undefined,
      (e: unknown) => e,
    );
  expect(isSudoCanceled(err)).toBe(true);
  expect(seen).toHaveLength(1);
});

test("a read never opens the confirmation by itself, withSudo asks once and repeats it", async () => {
  const { seen, stop, prompts } = sudoFlow(true);
  const err = await getAuthStatus().then(
    () => undefined,
    (e: unknown) => e,
  );
  expect(err).toMatchObject({ code: "sudo_required" });
  expect(prompts.count).toBe(0);
  seen.length = 0;
  await withSudo(() => getAuthStatus()).finally(stop);
  expect(prompts.count).toBe(1);
  expect(seen).toHaveLength(2);
});

test("a change refused again after confirming asks only once", async () => {
  const { seen, stop, prompts } = sudoFlow(true, 2);
  const err = await withSudo(() => deleteOutboundRule({ path: { id: "r1" } }))
    .finally(stop)
    .then(
      () => undefined,
      (e: unknown) => e,
    );
  expect(err).toMatchObject({ code: "sudo_required", sudoAsked: true });
  expect(prompts.count).toBe(1);
  expect(seen).toHaveLength(2);
});

test("a read refused again after confirming is marked as asked", async () => {
  const { stop, prompts } = sudoFlow(true, 2);
  const err = await withSudo(() => withSudo(() => getAuthStatus()))
    .finally(stop)
    .then(
      () => undefined,
      (e: unknown) => e,
    );
  expect(err).toMatchObject({ code: "sudo_required", sudoAsked: true });
  expect(prompts.count).toBe(1);
});
