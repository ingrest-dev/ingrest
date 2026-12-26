# Edge layers benchmark

What each Ingrest web server setting costs, measured against a hand-tuned nginx built from the same edge image on the same host.
Published results: [docs/bench](../../docs/bench/README.md).

## Hosts

- `TARGET`: Ingrest with the web server deployed (2 vCPU, 4 GB, fresh Debian 13 for published runs). Nothing else runs on it.
- `GEN`: load generator with Docker (k6 `2.4.0`, pinned by digest) and curl. Never the target: on 2 cores it eats the CPU it measures.
- `BACKEND`: trivial nginx answering `{"ok":true}` on port 8080 for the proxy cases. Not the target either.
- The machine running the script: Docker, jq, ssh to all three.

## Run

```
TARGET=root@192.0.2.10 GEN=root@192.0.2.11 BACKEND=root@192.0.2.11 CPU="AMD Ryzen 7 (Zen 4), up to 4.9 GHz" ./layers.sh
```

Options: `SECS` (measured run, 30), `WARM` (warmup, 5), `RUNS` (closed-loop runs per case, 3), `VUS` (64),
`MODES` (default `tuned bare defaults perf shield waf1 waf2 skiplog tuned_end`), `CASES` (`scenario:transport` list for every mode,
overrides the matrix below), `BASE` (mode the "vs" column and the open-loop rate refer to, `tuned`), `TEMPLATE` (`starlight` or
`blog`), `OUT` (results directory). `QUICK=1`: modes `tuned perf shield`, cases `s1k page-br proxy post`, one run each, about 15 minutes.

Each case takes about 2 min 15 s (warmup, three closed-loop runs, one open-loop run); the default matrix has 50 cases, about 1 h 50 min:

| Mode | Cases | Why |
|---|---|---|
| tuned | all 12 | the base every other mode refers to |
| bare | s1k, page-id, proxy, post | no compression: the other page cases equal page-id |
| defaults | s1k (h2, h1, newconn), page-id, proxy, post | no compression; connection and TLS cost of the Ingrest config |
| perf | s1k, page-br/zstd/gzip, fly-br/zstd/gzip, proxy, post | where the encoding and ready copies vs on the fly matter |
| shield | s1k, s1k newconn, page-br, fly-br, proxy, post | per-request Lua; newconn for the TLS hello hook |
| waf1, waf2 | s1k, page-br, proxy, post | the WAF costs per request, not per encoding or connection |
| skiplog | s1k, page-br, fly-br | panel CPU with fewer log lines; s1k is html, logged either way (control) |
| tuned_end | s1k, page-br | drift check |

The Ingrest access log grows by a few GB per hour of load: keep enough free disk on the target.

## Site

The test site is a ready archive in git, so every run measures the same bytes: `astro-starlight.tar.gz` (Starlight 0.43.3
`examples/basics`, docs site with CSS, JS and Pagefind search, 34 files) or `astro-blog.tar.gz` (Astro 7.5.1 `examples/blog`, no JS,
CSS inlined, half the files are images and fonts). `layers.sh` records its sha256 in `target.txt`. Licenses: `astro/LICENSES.md`.

`LOCK=<package-lock.json> TEMPLATE=<starlight|blog> astro.sh` rebuilds an archive, only needed to move to a new template version. Set
the tag and its sha256 in the script, then create the lockfile in the unpacked template, in the same image (npm ignores packages
published after the date; the archives in git were built with `2026-12-15T11:31:38Z`):

```
npm install --package-lock-only --ignore-scripts --before=<date>
```

The script installs with `npm ci`, which checks every package against the lockfile, in `node:26.15.0-trixie-slim` (pinned by digest,
Astro telemetry off). The lockfile stays out of git: nothing in the repository installs from it. A rebuilt archive is a new site: do
not compare its numbers with older runs. `astro/precompress.mjs` writes `.gz` (level 9), `.br` (quality 11) and `.zst` (level 19) next
to every text file of at least 256 bytes and lists the files in `paths.txt` (path, has copies, size).

On the target the site is unpacked twice into `bench-static`: `/astro/` with the ready copies and `/fly/` without them.
The script also creates `bench-proxy`, a self-signed certificate (P-256) and `1k.html`.

## Modes

| Mode | Settings |
|---|---|
| tuned | edge image with a hand-written config: ready copies and on-the-fly gzip/brotli/zstd at the Ingrest levels, open_file_cache, TLS as the edge, buffered access log, keepalive to the backend; no proxy cache, so `perf` with its microcache can pass it on Proxy GET |
| bare | official `nginx:<edge version>`, plain config: no compression, unbuffered access log |
| defaults | Ingrest sites as created: no compression, no cache, Shield off, no WAF |
| perf | compression on (ready copies served), browser cache headers, proxy microcache, upstream keepalive 32; HTTP/3 stays off (needs QUIC on for the whole web server, k6 speaks HTTP/2) |
| shield | perf + Shield `on` for both sites, presets `generic` and `wordpress-probes` (not `api`: its 600 per minute limit answers 429) |
| waf1 | shield + OWASP CRS paranoia 1, blocking |
| waf2 | shield + OWASP CRS paranoia 2, blocking |
| skiplog | shield without the WAF, `logs.skip_static` on the static site: css, js, images, fonts and media answered 200/206/304 stay out of the access log |
| tuned_end | tuned again: over ~3% off the first tuned run means drift (throttling, noise); the session is void |

Each Ingrest mode sets every site setting above itself, so `MODES` can list them in any order and a rerun on the same target starts clean.

`tuned` and `bare` run as containers `bench-tuned` and `bench-bare` on port 9443 only during their modes. `tuned` uses the
brotli and zstd `load_module` lines and `mime.types` of the running edge, and its compression types are the Ingrest defaults.

## Cases

| Case | Request |
|---|---|
| `s1k` | static 1 KB, identity: per-request cost (TLS, HTTP/2, Lua, log) |
| `page-br`, `page-zstd`, `page-gzip`, `page-id` | every file of the site in turn from `/astro/`, with that `Accept-Encoding` |
| `fly-br`, `fly-zstd`, `fly-gzip` | the same files from `/fly/`: compressed on every request |
| `proxy` | GET through the proxy site |
| `post` | 1 KB JSON POST through the proxy site (the WAF reads bodies) |

All over HTTPS with HTTP/2; `s1k` also over HTTP/1.1 keepalive (`h1`) and with a new TLS connection per request (`newconn`).
Before each mode a preflight asks for the largest compressible file in every encoding from `/astro/` and `/fly/` and stops on a non-200.

Each case: warmup (not counted), `RUNS` closed-loop runs (max RPS, median and spread reported), then one open-loop run at half
of the `BASE` median for latency p50/p99 without coordinated omission (`constant-arrival-rate`, dropped iterations recorded).

Per run: edge CPU ms per 1000 requests and memory (cgroup of `ingrest-edge`, `bench-tuned` or `bench-bare`), panel CPU ms per
1000 requests (`ingrest.service`: Shield tails the access log), CPU steal on the target, KB received per request and MB/s.
Page cases also report `Encoded %` (files with ready copies answered in the asked encoding) and `Ready copy %` (of those, answered
with `Content-Length`: a ready copy; on-the-fly compression has none). `defaults` and `bare` show 0 there: they do not compress.
Steal over ~1% or a spread over ~5% marks the case for a rerun.

Max RPS of `page-id` and of the `bare`/`defaults` page cases moves about 30 KB per request: on a VM bridge that reaches the
network limit (~1.3 GB/s in the Nov 6 stress test) before the CPU. Compare those by edge CPU ms/1k and open-loop latency.

The client sends a browser User-Agent: k6's own is a scanner UA that the generic preset bans. `Failed` must be 0; anything else
means a Shield rule or limit answered instead of the site.

## Host preparation (Proxmox, published runs)

- Other VMs on the host keep running (it is shared); the report says so. No ballooning on the target.
- Pin the target vCPUs to two whole physical cores (both SMT siblings, e.g. `qm set <vmid> --affinity 6,7,14,15`),
  the generator and backend to other cores. A snapshot rollback restores the old config: set `--cores` and `--affinity` after it, before `qm start`.
- Governor and EPP `performance` on every core (kept across reboots by `/etc/tmpfiles.d/cpu-performance.conf`); boost stays on.
- `CPU` names the processor in the report by family, generation and top clock, never the exact model: `AMD Ryzen 7 (Zen 4), up to 4.9 GHz`.
- Target idle: no backups, scans, updates or cron during the run.

## Limits

- Generator and target share one physical CPU (L3 cache, memory bandwidth): the % of `tuned` holds, absolute RPS are a guide only.
- No real network: traffic crosses a virtual bridge on the host, no internet latency or bandwidth limits.
- One machine size (2 vCPU); 1 vCPU and 4+ vCPU can rank the costs differently.
- Max RPS is a saturation test: static servers rarely run at 100% CPU, so per-request CPU and the latency at half load matter more in practice.
- Two runs on the same setup differ by up to 3-4% in `tuned`: differences below that between runs are noise (within one run they hold).
- Not measured: disk writes and log volume, HTTP/3, large files.

## Output

`results.jsonl` (one line per run), `report.md` (summary per mode, then case x mode tables for throughput, latency and edge CPU,
checks for failures, noise and drift, all numbers folded at the end; rebuild it with `./report.sh <dir>`), `target.txt` (Ingrest version, kernel, CPU, Docker, edge
image, site tarball sha256). Results are relative to tuned nginx on the same hardware, not "RPS of a VPS".
