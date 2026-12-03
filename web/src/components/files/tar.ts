const enc = new TextEncoder();
const BLOCK = 512;

export interface TarEntry {
  name: string;
  file?: File;
}

function octal(buf: Uint8Array, off: number, len: number, value: number) {
  buf.set(enc.encode(value.toString(8).padStart(len - 1, "0")), off);
}

function header(name: Uint8Array, size: number, type: string, mode: number, mtime: number) {
  const h = new Uint8Array(BLOCK);
  h.set(name.subarray(0, 100), 0);
  octal(h, 100, 8, mode);
  octal(h, 108, 8, 0);
  octal(h, 116, 8, 0);
  octal(h, 124, 12, size);
  octal(h, 136, 12, mtime);
  h.fill(0x20, 148, 156);
  h[156] = type.charCodeAt(0);
  h.set(enc.encode("ustar\x0000"), 257);
  const sum = h.reduce((a, b) => a + b, 0);
  h.set(enc.encode(sum.toString(8).padStart(6, "0") + "\x00 "), 148);
  return h;
}

function paxRecord(key: string, value: string) {
  const body = ` ${key}=${value}\n`;
  const n = enc.encode(body).length;
  let len = n + String(n).length;
  len = n + String(len).length;
  return enc.encode(`${len}${body}`);
}

function padding(size: number) {
  const rest = size % BLOCK;
  return rest ? new Uint8Array(BLOCK - rest) : null;
}

export function tarBlob(entries: TarEntry[]): Blob {
  const parts: BlobPart[] = [];
  for (const e of entries) {
    const dir = !e.file;
    const name = dir ? `${e.name}/` : e.name;
    const raw = enc.encode(name);
    const size = e.file?.size ?? 0;
    const mtime = Math.floor((e.file?.lastModified ?? Date.now()) / 1000);
    if (raw.length > 100) {
      const pax = paxRecord("path", name);
      parts.push(header(enc.encode("PaxHeader"), pax.length, "x", 0o644, mtime), pax);
      const pad = padding(pax.length);
      if (pad) parts.push(pad);
    }
    parts.push(header(raw, size, dir ? "5" : "0", dir ? 0o755 : 0o644, mtime));
    if (e.file) {
      parts.push(e.file);
      const pad = padding(size);
      if (pad) parts.push(pad);
    }
  }
  parts.push(new Uint8Array(BLOCK * 2));
  return new Blob(parts, { type: "application/x-tar" });
}
