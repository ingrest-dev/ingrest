import { Upload } from "tus-js-client";
import { CSRF_HEADER, getCsrfToken } from "@/api/csrf";
import { tarBlob, type TarEntry } from "@/components/files/tar";
import { confirmLinkedPaths, linkedPathsOf } from "@/composables/linkedPath";
import { currentNode, LOCAL_NODE, NODE_HEADER } from "@/composables/node";
import { requestSudo } from "@/composables/sudo";
import { createStore, useStore } from "@/lib/store";
import { queryClient } from "@/queryClient";

export interface UploadItem {
  id: number;
  node: string;
  name: string;
  dir: string;
  rel: string;
  size: number;
  sent: number;
  count: number;
  skipped: number;
  state: "queued" | "uploading" | "done" | "error" | "canceled";
  error: string;
  code: string;
  bundle?: TarEntry[];
  file?: File;
  upload?: Upload;
}

export interface UploadFile {
  file: File;
  rel: string;
}

export interface Dropped {
  files: UploadFile[];
  dirs: string[];
}

const CONCURRENCY = 4;
const BUNDLE_MIN = 20;
const SMALL = 4 << 20;
const BUNDLE_BYTES = 64 << 20;
const BUNDLE_FILES = 2000;

const uploads = createStore<UploadItem[]>([]);

export function useUploadItems() {
  return useStore(uploads);
}

let seq = 0;

const realDirs = new Map<string, string>();
const dirKey = (item: UploadItem) => `${item.node}|${item.dir}`;

function problemOf(err: unknown): { code: string; detail: string; linked?: string } {
  const body =
    (err as { originalResponse?: { getBody(): string } })?.originalResponse?.getBody?.() ?? "";
  try {
    const p = JSON.parse(body) as { code?: string; detail?: string };
    return { code: p.code ?? "", detail: p.detail ?? "", linked: linkedPathsOf(p)[0] };
  } catch {
    return { code: "", detail: err instanceof Error ? err.message : String(err) };
  }
}

function relOf(f: File) {
  const rel = f.webkitRelativePath;
  return rel ? rel.split("/").slice(0, -1).join("/") : "";
}

function readEntries(reader: FileSystemDirectoryReader) {
  return new Promise<FileSystemEntry[]>((resolve, reject) => reader.readEntries(resolve, reject));
}

async function walk(entry: FileSystemEntry, rel: string, out: Dropped) {
  if (entry.isFile) {
    const file = await new Promise<File>((resolve, reject) =>
      (entry as FileSystemFileEntry).file(resolve, reject),
    );
    out.files.push({ file, rel });
    return;
  }
  if (!entry.isDirectory) return;
  const sub = rel ? `${rel}/${entry.name}` : entry.name;
  const reader = (entry as FileSystemDirectoryEntry).createReader();
  let found = 0;
  for (let batch = await readEntries(reader); batch.length; batch = await readEntries(reader)) {
    for (const e of batch) await walk(e, sub, out);
    found += batch.length;
  }
  if (!found) out.dirs.push(sub);
}

type TusRequest = {
  getUnderlyingObject(): unknown;
  setHeader(k: string, v: string): void;
};

function authorizeFor(node: string) {
  return (req: TusRequest) => {
    (req.getUnderlyingObject() as XMLHttpRequest).withCredentials = true;
    req.setHeader(CSRF_HEADER, getCsrfToken());
    if (node !== LOCAL_NODE) req.setHeader(NODE_HEADER, node);
  };
}

export function uploadOne(
  file: File,
  dir: string,
  name: string,
  onProgress: (sent: number) => void,
) {
  const authorize = authorizeFor(currentNode.get());
  const send = () =>
    new Promise<void>((resolve, reject) => {
      new Upload(file, {
        endpoint: "/api/v1/files/uploads",
        chunkSize: 16 << 20,
        retryDelays: [0, 1000, 3000],
        storeFingerprintForResuming: false,
        metadata: { filename: name, dir, overwrite: "1" },
        onBeforeRequest: authorize,
        onProgress: (sent) => onProgress(Math.min(sent, file.size)),
        onSuccess: () => resolve(),
        onError: reject,
      }).start();
    });
  const failure = (err: unknown) => {
    const p = problemOf(err);
    return new Error(p.detail || p.code);
  };
  return send().catch(async (err: unknown) => {
    if (problemOf(err).code !== "sudo_required") throw failure(err);
    await requestSudo();
    await send().catch((again: unknown) => {
      throw failure(again);
    });
  });
}

export function droppedFiles(dt: DataTransfer): Promise<Dropped> {
  const entries = Array.from(dt.items)
    .filter((i) => i.kind === "file")
    .map((i) => i.webkitGetAsEntry?.())
    .filter((e): e is FileSystemEntry => !!e);
  if (!entries.length)
    return Promise.resolve({
      files: Array.from(dt.files).map((file) => ({ file, rel: "" })),
      dirs: [],
    });
  return (async () => {
    const out: Dropped = { files: [], dirs: [] };
    for (const e of entries) await walk(e, "", out);
    return out;
  })();
}

function pickedFiles(list: FileList): Dropped {
  return { files: Array.from(list).map((file) => ({ file, rel: relOf(file) })), dirs: [] };
}

function bundles(files: UploadFile[], dirs: string[]) {
  const out: TarEntry[][] = [];
  let cur: TarEntry[] = dirs.map((name) => ({ name }));
  let bytes = 0;
  for (const f of files) {
    if (cur.length >= BUNDLE_FILES || (bytes > 0 && bytes + f.file.size > BUNDLE_BYTES)) {
      out.push(cur);
      cur = [];
      bytes = 0;
    }
    cur.push({ name: f.rel ? `${f.rel}/${f.file.name}` : f.file.name, file: f.file });
    bytes += f.file.size;
  }
  if (cur.length) out.push(cur);
  return out;
}

function find(id: number) {
  return uploads.get().find((i) => i.id === id);
}

function patch(id: number, p: Partial<UploadItem>) {
  uploads.set((list) => list.map((i) => (i.id === id ? { ...i, ...p } : i)));
}

function drop(id: number) {
  uploads.set((list) => list.filter((i) => i.id !== id));
}

export function nextQueued(items: UploadItem[], limit = CONCURRENCY): UploadItem[] {
  let active = items.filter((i) => i.state === "uploading").length;
  const out: UploadItem[] = [];
  for (const item of items) {
    if (active >= limit) break;
    if (item.state !== "queued") continue;
    out.push(item);
    active++;
  }
  return out;
}

function pump() {
  for (const item of nextQueued(uploads.get())) start(item.id, false);
}

function settle(id: number) {
  pump();
  const item = find(id);
  if (!item || item.state !== "done" || item.skipped) return;
  setTimeout(() => {
    if (find(id)?.state === "done") drop(id);
  }, 4000);
}

function start(id: number, overwrite: boolean, retried = false) {
  const item = find(id);
  if (!item) return;
  const blob = item.bundle ? tarBlob(item.bundle) : item.file!;
  const meta: Record<string, string> = {
    filename: item.bundle ? "bundle.tar" : item.name,
    dir: item.dir,
  };
  if (item.rel) meta.relative = item.rel;
  if (item.bundle) meta.bundle = "1";
  if (overwrite) meta.overwrite = "1";
  const real = realDirs.get(dirKey(item));
  if (real) meta.real_path = real;
  const up = new Upload(blob, {
    endpoint: "/api/v1/files/uploads",
    chunkSize: 16 << 20,
    retryDelays: [0, 1000, 3000, 5000, 10000],
    removeFingerprintOnSuccess: true,
    storeFingerprintForResuming: !item.bundle,
    fingerprint: async () =>
      [
        "ingrest",
        item.node,
        item.dir,
        item.rel,
        item.name,
        item.size,
        item.file?.lastModified,
      ].join("|"),
    metadata: meta,
    onBeforeRequest: authorizeFor(item.node),
    onShouldRetry(err) {
      const status =
        (err as { originalResponse?: { getStatus(): number } }).originalResponse?.getStatus() ?? 0;
      return status === 0 || status >= 500 || status === 423 || status === 429;
    },
    onProgress(sent) {
      patch(id, { sent: Math.min(sent, item.size) });
    },
    onSuccess(payload) {
      patch(id, {
        sent: item.size,
        skipped: Number(payload.lastResponse.getHeader("Upload-Skipped") ?? 0) || 0,
        state: "done",
      });
      void queryClient.invalidateQueries({ queryKey: ["files"] });
      settle(id);
    },
    async onError(err) {
      const p = problemOf(err);
      if (p.code === "sudo_required" && !retried) {
        try {
          await requestSudo();
          start(id, overwrite, true);
          return;
        } catch {
          patch(id, { state: "canceled" });
          settle(id);
          return;
        }
      }
      if (p.linked && p.linked !== meta.real_path) {
        const key = dirKey(item);
        if (p.linked === realDirs.get(key) || (await confirmLinkedPaths(item.node, [p.linked]))) {
          realDirs.set(key, p.linked);
          start(id, overwrite, retried);
        } else {
          patch(id, { state: "canceled" });
          settle(id);
        }
        return;
      }
      patch(id, { state: "error", code: p.code, error: p.detail || p.code });
      settle(id);
    },
  });
  patch(id, { upload: up, state: "uploading", error: "", code: "", skipped: 0 });
  if (item.bundle) {
    up.start();
    return;
  }
  void up.findPreviousUploads().then((prev) => {
    if (prev.length) up.resumeFromPreviousUpload(prev[0]!);
    up.start();
  });
}

type Planned = Omit<UploadItem, "id" | "node" | "sent" | "skipped" | "state" | "error" | "code">;

function queue(item: Planned, node: string) {
  const next: UploadItem = {
    ...item,
    id: ++seq,
    node,
    sent: 0,
    skipped: 0,
    state: "queued",
    error: "",
    code: "",
  };
  uploads.set((list) => [...list, next]);
}

export function planUploads(input: Dropped, dir: string) {
  const { files, dirs } = input;
  const small = files.filter((f) => f.file.size <= SMALL);
  const packed = new Set(small.length >= BUNDLE_MIN ? small : []);
  const out: Planned[] = [];
  for (const f of files) {
    if (packed.has(f)) continue;
    out.push({ name: f.file.name, dir, rel: f.rel, size: f.file.size, count: 1, file: f.file });
  }
  if (packed.size || dirs.length) {
    for (const entries of bundles([...packed], dirs)) {
      const size = entries.reduce((a, e) => a + (e.file?.size ?? 0), 0);
      out.push({
        name: "",
        dir,
        rel: "",
        size,
        count: entries.filter((e) => e.file).length,
        bundle: entries,
      });
    }
  }
  return out;
}

function addUploads(input: FileList | Dropped, dir: string, node = currentNode.get()) {
  for (const item of planUploads(input instanceof FileList ? pickedFiles(input) : input, dir))
    queue(item, node);
  pump();
}

function cancelUpload(item: UploadItem) {
  const cur = find(item.id);
  if (cur?.state === "uploading") void cur.upload?.abort(true);
  drop(item.id);
  pump();
}

function cancelAllUploads() {
  for (const item of uploads.get()) cancelUpload(item);
}

function replaceUpload(item: UploadItem) {
  patch(item.id, { sent: 0 });
  start(item.id, true);
}

export function useUploads() {
  return {
    add: addUploads,
    cancel: cancelUpload,
    cancelAll: cancelAllUploads,
    replace: replaceUpload,
  };
}
