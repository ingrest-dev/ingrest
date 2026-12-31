import { useEffect } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { answerLinkedPath, linkedPaths } from "./linkedPath";
import { createDirectory } from "@/api/gen";
import { LOCAL_NODE, NODE_HEADER, setCurrentNode } from "./node";
import { uploadOne, useUploadItems, useUploads } from "./uploads";
import { render } from "../../test/render";

type Sent = {
  method: string;
  url: string;
  node: string;
  real: string;
  answer: () => void;
  link: (path: string) => void;
};

let sent: Sent[] = [];
let up!: ReturnType<typeof useUploads>;
const ready = (uploads: typeof up) => {
  up = uploads;
};

class FakeRequest {
  upload = {};
  status = 0;
  responseText = "";
  withCredentials = false;
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  private method = "";
  private url = "";
  private headers: Record<string, string> = {};
  private reply: Record<string, string> = {};
  open(method: string, url: string) {
    this.method = method;
    this.url = url;
  }
  setRequestHeader(k: string, v: string) {
    this.headers[k] = v;
  }
  getResponseHeader(k: string) {
    return this.reply[k] ?? null;
  }
  abort() {}
  send(body?: Blob) {
    const length = Number(this.headers["Upload-Offset"] ?? 0) + (body?.size ?? 0);
    sent.push({
      method: this.method,
      url: this.url,
      node: this.headers[NODE_HEADER] ?? LOCAL_NODE,
      real: atob(/real_path (\S+?)(,|$)/.exec(this.headers["Upload-Metadata"] ?? "")?.[1] ?? ""),
      answer: () => {
        this.status = this.method === "POST" ? 201 : 204;
        this.reply = { "Upload-Offset": String(length), Location: `/files/${sent.length}` };
        this.onload?.();
      },
      link: (path) => {
        this.status = 409;
        this.responseText = JSON.stringify({ code: "linked_path", errors: [{ value: path }] });
        this.onload?.();
      },
    });
  }
}

function Probe() {
  const uploads = useUploads();
  useEffect(() => ready(uploads));
  return <p>{useUploadItems().length}</p>;
}

beforeEach(() => {
  sent = [];
  localStorage.clear();
  vi.stubGlobal("XMLHttpRequest", FakeRequest);
});

afterEach(() => {
  up.cancelAll();
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
});

const file = (name: string, size = 10) => new File([new Uint8Array(size)], name);

async function answerAll(until: () => boolean) {
  let done = 0;
  await vi.waitFor(() => {
    while (done < sent.length) sent[done++]!.answer();
    expect(until()).toBe(true);
  });
}

it.each([
  ["n1", LOCAL_NODE],
  [LOCAL_NODE, "n1"],
])("uploads started on %s stay there after a switch to %s", async (from, to) => {
  setCurrentNode(from);
  await using _ = await render(<Probe />);
  const files = Array.from({ length: 6 }, (_, i) => ({ file: file(`f${i}`), rel: "" }));
  up.add({ files: [...files, { file: file("big", 20 << 20), rel: "" }], dirs: [] }, "/srv");
  await vi.waitFor(() => expect(sent).toHaveLength(4));
  setCurrentNode(to);
  await answerAll(() => sent.filter((s) => s.method === "POST").length === 7 && sent.length >= 9);
  expect(new Set(sent.map((s) => s.node))).toEqual(new Set([from]));
});

it("a stored upload is resumed only on its node", async () => {
  await using _ = await render(<Probe />);
  const big = file("big", 20 << 20);
  up.add({ files: [{ file: big, rel: "" }], dirs: [] }, "/srv");
  await vi.waitFor(() => expect(sent).toHaveLength(1));
  sent[0]!.answer();
  await vi.waitFor(() => expect(sent).toHaveLength(2));
  setCurrentNode("n1");
  up.add({ files: [{ file: big, rel: "" }], dirs: [] }, "/srv");
  await vi.waitFor(() => expect(sent).toHaveLength(3));
  expect(sent[2]).toMatchObject({ method: "POST", node: "n1" });
});

it("a single upload keeps its node", async () => {
  setCurrentNode("n1");
  const done = uploadOne(file("one", 20 << 20), "/srv", "one", () => {});
  await vi.waitFor(() => expect(sent).toHaveLength(1));
  setCurrentNode(LOCAL_NODE);
  let finished = false;
  void done.then(() => (finished = true));
  await answerAll(() => finished);
  expect(sent.length).toBeGreaterThan(2);
  expect(new Set(sent.map((s) => s.node))).toEqual(new Set(["n1"]));
});

it("a confirmed link counts only for its server", async () => {
  await using _ = await render(<Probe />);
  const add = (name: string) =>
    up.add({ files: [{ file: file(name), rel: "" }], dirs: [] }, "/srv/x");
  const next = async (n: number) => {
    await vi.waitFor(() => expect(sent).toHaveLength(n));
    return sent[n - 1]!;
  };
  const confirm = async () => {
    await vi.waitFor(() => expect(linkedPaths.get()).toHaveLength(1));
    answerLinkedPath(true);
  };
  setCurrentNode("n1");
  add("a");
  const first = await next(1);
  expect(first).toMatchObject({ node: "n1", real: "" });
  setCurrentNode(LOCAL_NODE);
  first.link("/data/x");
  await confirm();
  expect(await next(2)).toMatchObject({ node: "n1", real: "/data/x" });
  add("b");
  const local = await next(3);
  expect(local).toMatchObject({ node: LOCAL_NODE, real: "" });
  local.link("/data/x");
  await confirm();
  expect(await next(4)).toMatchObject({ node: LOCAL_NODE, real: "/data/x" });
  setCurrentNode("n1");
  add("c");
  expect(await next(5)).toMatchObject({ node: "n1", real: "/data/x" });
});

it("an upload and an action on another server ask separately about the same path", async () => {
  const real = "/srv/sites/b";
  const actions: string[] = [];
  vi.stubGlobal("fetch", async (req: Request) => {
    const node = req.headers.get(NODE_HEADER) ?? LOCAL_NODE;
    const confirmed = new URL(req.url).searchParams.get("real_path") ?? "";
    actions.push(`${node} ${confirmed}`);
    return confirmed
      ? new Response(null, { status: 204 })
      : Response.json({ code: "linked_path", errors: [{ value: real }] }, { status: 409 });
  });
  await using _ = await render(<Probe />);
  setCurrentNode("n1");
  up.add({ files: [{ file: file("one"), rel: "" }], dirs: [] }, "/srv/sites/a/link");
  await vi.waitFor(() => expect(sent).toHaveLength(1));
  setCurrentNode(LOCAL_NODE);
  sent[0]!.link(real);
  await vi.waitFor(() => expect(linkedPaths.get()).toHaveLength(1));
  const action = createDirectory({ body: { path: "/srv/sites/a/link/d" } });
  await vi.waitFor(() => expect(linkedPaths.get()).toHaveLength(2));
  expect(linkedPaths.get().map((q) => q.paths)).toEqual([[real], [real]]);

  answerLinkedPath(true);
  await vi.waitFor(() => expect(sent).toHaveLength(2));
  expect(sent.map((s) => [s.node, s.real])).toEqual([
    ["n1", ""],
    ["n1", real],
  ]);
  expect(actions).toEqual([`${LOCAL_NODE} `]);
  expect(linkedPaths.get()).toHaveLength(1);

  answerLinkedPath(false);
  await expect(action).rejects.toMatchObject({ code: "linked_path" });
  expect(actions).toHaveLength(1);
  expect(sent).toHaveLength(2);
});
