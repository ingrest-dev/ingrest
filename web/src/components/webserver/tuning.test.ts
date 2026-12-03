import { describe, expect, it } from "vite-plus/test";
import type { EdgeTuning } from "@/api/gen";
import { tuningChanges } from "./tuning";

const saved: EdgeTuning = {
  workers: 0,
  connections: 16384,
  rlimit_nofile: 65536,
  keepalive_timeout: 65,
  ssl_session_cache: 10,
  multi_accept: false,
  reuseport: false,
  sendfile: true,
  server_tokens: false,
  quic: false,
  open_file_cache: 0,
  default_server: "reject",
  compression: {
    gzip_level: 4,
    brotli_level: 4,
    zstd_level: 3,
    min_length: 256,
    types: ["text/css"],
  },
};

describe("tuningChanges", () => {
  it("follows each edit of the form", () => {
    let draft: EdgeTuning = { ...saved, ipv6: "auto" };
    const steps: [string, (d: EdgeTuning) => EdgeTuning, number][] = [
      ["untouched", (d) => d, 0],
      ["quic_bpf on", (d) => ({ ...d, quic_bpf: true }), 1],
      ["quic_bpf off again", (d) => ({ ...d, quic_bpf: false }), 0],
      ["quic on", (d) => ({ ...d, quic: true }), 1],
      ["quic off again", (d) => ({ ...d, quic: false }), 0],
      ["gzip level", (d) => ({ ...d, compression: { ...d.compression, gzip_level: 6 } }), 1],
      ["gzip level back", (d) => ({ ...d, compression: { ...d.compression, gzip_level: 4 } }), 0],
      [
        "types",
        (d) => ({ ...d, compression: { ...d.compression, types: ["text/css", "font/otf"] } }),
        1,
      ],
      ["and workers", (d) => ({ ...d, workers: 4 }), 2],
      ["ipv6 off", (d) => ({ ...d, ipv6: "off" }), 3],
    ];
    for (const [name, edit, want] of steps) {
      draft = edit(draft);
      expect(tuningChanges(saved, draft), name).toBe(want);
    }
  });
});
