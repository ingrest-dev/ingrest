import { afterEach, expect, test, vi } from "vite-plus/test";
import {
  createDirectory,
  createOutboundRule,
  deleteFiles,
  deleteOutboundRule,
  getAuthStatus,
  listNodes,
} from "@/api/gen";
import { client } from "@/api/gen/client.gen";
import { setCsrfToken } from "@/api/csrf";
import { ApiError, isNetworkError } from "@/api/http";
import { answerLinkedPath, confirmLinkedPaths, linkedPaths } from "@/composables/linkedPath";
import { atNode, LOCAL_NODE, NODE_HEADER, setCurrentNode } from "@/composables/node";
import { isSudoCanceled, sudoDone, sudoOpen, withSudo } from "@/composables/sudo";
import { describeError } from "@/composables/feedback";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

client.setConfig({ baseUrl: "http://panel.test/api/v1" });

afterEach(() => {
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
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

const nodeOf = (req: Request) => req.headers.get(NODE_HEADER) ?? LOCAL_NODE;
const settled = () => new Promise((r) => setTimeout(r, 20));

function heldFetch() {
  const seen: string[] = [];
  const answers: ((res: Response) => void)[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((req: Request) => {
      seen.push(`${nodeOf(req)} ${req.method} ${new URL(req.url).pathname.slice(7)}`);
      return new Promise<Response>((resolve) => answers.push(resolve));
    }),
  );
  return { seen, answer: (res: Response) => answers.shift()!(res) };
}

const rule = { path: { id: "r1" } };

for (const [name, reply] of Object.entries({
  "an answer": () => Response.json({}),
  "an error": () => Response.json({ status: 409, code: "conflict" }, { status: 409 }),
  "a sudo request": () => Response.json({ status: 403, code: "sudo_required" }, { status: 403 }),
})) {
  for (const [from, to] of [
    ["n1", LOCAL_NODE],
    [LOCAL_NODE, "n1"],
    ["n1", "n2"],
  ] as const) {
    test(`${name} after the switch from ${from} to ${to} does not go on with the action`, async () => {
      const { seen, answer } = heldFetch();
      setCurrentNode(from);
      const next = vi.fn(() => deleteOutboundRule(rule));
      void withSudo(() => deleteOutboundRule(rule)).then(next, next);
      await vi.waitFor(() => expect(seen).toHaveLength(1));
      setCurrentNode(to);
      answer(reply());
      await settled();
      expect(next).not.toHaveBeenCalled();
      expect(sudoOpen.get()).toBe(false);
      expect(seen).toEqual([`${from} DELETE /outbound/rules/r1`]);
    });
  }
}

test("a body that ends after the switch does not go on with the action", async () => {
  const { seen, answer } = heldFetch();
  setCurrentNode("n1");
  const next = vi.fn();
  void deleteOutboundRule(rule).then(next, next);
  await vi.waitFor(() => expect(seen).toHaveLength(1));
  let end!: () => void;
  answer(
    new Response(
      new ReadableStream({
        start(c) {
          end = () => {
            c.enqueue(new TextEncoder().encode("{}"));
            c.close();
          };
        },
      }),
      { headers: { "Content-Type": "application/json" } },
    ),
  );
  await settled();
  setCurrentNode(LOCAL_NODE);
  end();
  await settled();
  expect(next).not.toHaveBeenCalled();
});

test("an action pinned to its node finishes there after a switch", async () => {
  const { seen, answer } = heldFetch();
  setCurrentNode("n1");
  const at = atNode();
  const done = (async () => {
    await deleteOutboundRule({ ...at, ...rule });
    await deleteOutboundRule({ ...at, ...rule });
  })();
  await vi.waitFor(() => expect(seen).toHaveLength(1));
  setCurrentNode(LOCAL_NODE);
  answer(Response.json({}));
  await vi.waitFor(() => expect(seen).toHaveLength(2));
  answer(Response.json({}));
  await done;
  expect(seen).toEqual(["n1 DELETE /outbound/rules/r1", "n1 DELETE /outbound/rules/r1"]);
});

test("a call only the controller answers goes on after a switch", async () => {
  const { seen, answer } = heldFetch();
  setCurrentNode("n1");
  const next = vi.fn();
  void listNodes().then(next);
  await vi.waitFor(() => expect(seen).toHaveLength(1));
  setCurrentNode(LOCAL_NODE);
  answer(Response.json({ items: [] }));
  await vi.waitFor(() => expect(next).toHaveBeenCalled());
});

function linkedFlow(answer: boolean, reals = ["/mnt/a b"]) {
  const seen: { url: string; method: string; body: string; type: string | null }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (req: Request) => {
      const url = new URL(req.url);
      seen.push({
        url: url.pathname + url.search,
        method: req.method,
        body: await req.text(),
        type: req.headers.get("Content-Type"),
      });
      if (seen.length === 1)
        return Response.json({ status: 403, code: "sudo_required" }, { status: 403 });
      return url.searchParams.getAll("real_path").join() === reals.join()
        ? new Response(null, { status: 204 })
        : Response.json(
            {
              status: 409,
              code: "linked_path",
              errors: reals.map((value) => ({ location: "query.real_path", value })),
            },
            { status: 409 },
          );
    }),
  );
  const stopSudo = sudoOpen.subscribe(() => {
    if (sudoOpen.get()) queueMicrotask(() => sudoDone(true));
  });
  const asked: string[][] = [];
  const stopLinks = linkedPaths.subscribe(() => {
    const [q] = linkedPaths.get();
    if (!q) return;
    asked.push(q.paths);
    queueMicrotask(() => answerLinkedPath(answer));
  });
  return {
    seen,
    asked,
    stop() {
      stopSudo();
      stopLinks();
    },
  };
}

test("a path that leads through a link is repeated with the real path after a yes", async () => {
  const { seen, asked, stop } = linkedFlow(true);
  await createDirectory({ body: { path: "/srv/sites/a/b" } }).finally(stop);
  expect(asked).toEqual([["/mnt/a b"]]);
  expect(seen).toHaveLength(3);
  expect(seen[2]).toEqual({ ...seen[0], url: "/api/v1/files/mkdir?real_path=%2Fmnt%2Fa+b" });
});

test("every folder behind a link is named in one question", async () => {
  const reals = ["/srv/sites/b", "/mnt/x,y"];
  const { seen, asked, stop } = linkedFlow(true, reals);
  await deleteFiles({ body: { paths: ["/srv/sites/a/b/1", "/srv/sites/a/x/2"] } }).finally(stop);
  expect(asked).toEqual([reals]);
  expect(seen).toHaveLength(3);
  expect(new URLSearchParams(seen[2]!.url.split("?")[1]).getAll("real_path")).toEqual(reals);
  expect(seen[2]!.body).toBe(seen[0]!.body);
});

test("a conflict that names no real path asks nothing", async () => {
  const asked = vi.fn();
  const stop = linkedPaths.subscribe(asked);
  for (const body of [
    { status: 409, code: "linked_path" },
    { status: 409, code: "linked_path", errors: [] },
    { status: 409, code: "exists", errors: [{ value: "/mnt/x" }] },
  ]) {
    const send = vi.fn(async () => Response.json(body, { status: 409 }));
    vi.stubGlobal("fetch", send);
    await expect(createDirectory({ body: { path: "/srv/sites/a" } })).rejects.toMatchObject({
      code: body.code,
    });
    expect(send).toHaveBeenCalledTimes(1);
  }
  stop();
  expect(asked).not.toHaveBeenCalled();
});

test("a no leaves the refusal with a readable message", async () => {
  const { seen, stop } = linkedFlow(false);
  const err = await createDirectory({ body: { path: "/srv/sites/a/b" } })
    .finally(stop)
    .then(
      () => undefined,
      (e: unknown) => e,
    );
  expect(err).toMatchObject({ status: 409, code: "linked_path" });
  expect(describeError(err)).toContain("Nothing was changed");
  expect(seen).toHaveLength(2);
});

test("one answer serves every request that waits for the same paths on the same server", async () => {
  const waiting = [
    confirmLinkedPaths("n1", ["/a", "/b"]),
    confirmLinkedPaths("n1", ["/a", "/b"]),
    confirmLinkedPaths("n1", ["/a"]),
    confirmLinkedPaths(LOCAL_NODE, ["/a", "/b"]),
  ];
  expect(linkedPaths.get()).toHaveLength(3);
  answerLinkedPath(true);
  answerLinkedPath(false);
  answerLinkedPath(false);
  expect(await Promise.all(waiting)).toEqual([true, true, false, false]);
});
