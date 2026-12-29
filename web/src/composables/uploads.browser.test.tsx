import { useEffect } from "react";
import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { LOCAL_NODE, NODE_HEADER, setCurrentNode } from "./node";
import { uploadOne, useUploadItems, useUploads } from "./uploads";
import { render } from "../../test/render";

type Sent = { method: string; url: string; node: string; answer: () => void };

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
      answer: () => {
        this.status = this.method === "POST" ? 201 : 204;
        this.reply = { "Upload-Offset": String(length), Location: `/files/${sent.length}` };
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
