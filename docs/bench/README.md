# Web server benchmark

What each Ingrest web server setting costs, measured against a hand-tuned nginx built from the same edge image and run
on the same VM. Last run: **December 16, 2026**, development build of `0.2.4` (commit `21c4833`), edge image `1.31.11.3`
(nginx 1.31.11), Debian 13, kernel 6.12, Docker 29.10, 2 vCPU pinned to two physical cores of an AMD Ryzen 7 (Zen 4),
up to 4.9 GHz. Full report: [2026-12-16/report.md](2026-12-16/report.md); raw numbers in `results.jsonl` next to it.

The test site is an Astro Starlight build (34 files, with ready `.br`, `.zst` and `.gz` copies). k6 runs on another
VM and sends HTTPS with HTTP/2. Each case is measured in three closed-loop runs for the top rate, then in one run
at half the `tuned` rate for latency.

## Results

Throughput in % of `tuned` (100 = as fast as the hand-tuned nginx), worst to best case:

| Mode | Settings | % of tuned |
| --- | --- | ---: |
| `bare` | stock `nginx` image, plain config, no compression | 98–102 |
| `defaults` | Ingrest sites as created: no compression, no cache, Shield off | 73–95 |
| `perf` | compression with ready copies, browser cache, proxy microcache, upstream keepalive | 62–128 |
| `shield` | `perf` + Shield on (presets `generic`, `wordpress-probes`) | 62–123 |
| `waf1` | `shield` + OWASP CRS, paranoia 1, blocking | 9–64 |
| `waf2` | `shield` + OWASP CRS, paranoia 2, blocking | 7–66 |
| `skiplog` | `shield`, successful static file requests left out of the access log | 59–71 |
| `tuned_end` | `tuned` again at the end, drift check | 99–100 |

`tuned` itself: 30,750 requests per second for a 1 KB file, 17,630 for site files with ready brotli copies,
5,788 with brotli on the fly, 21,969 for a proxied GET and 15,433 for a proxied 1 KB POST.

## What it shows

- A site as created costs a fixed amount per request: 70 against 33 ms of edge CPU per 1000 requests for a 1 KB file.
  It shows on tiny responses (73%) and fades as the work per request grows (95% with a new TLS connection each time).
- Ready compressed copies matter more than any setting: `tuned` serves three times more brotli files with them than
  with brotli on the fly. Ingrest serves them as well (Ready copy 100% in the report).
- Shield adds little on top of `perf`: within the noise for static files and proxied requests.
- The proxy microcache passes `tuned` on proxied GETs (128%): `tuned` has no proxy cache, so this is the cache, not a faster server.
- The WAF leaves static files alone (61–66%, as `shield`) and costs a lot on proxied requests: on 2 vCPU a proxied site
  tops out at about 3,000 GETs or 1,400 POSTs per second at paranoia 1, about 2,200 and 1,000 at paranoia 2.
- The panel spends 7–12.5 ms of CPU per 1000 requests reading the access log for Shield and analytics. Leaving static
  files out of the log (`skiplog`) cuts that to 2–3 ms; throughput stays the same, as the web server is the limit.
- No failed requests, no noisy cases, CPU steal under 0.6%, `tuned_end` within 1% of `tuned`.

`skiplog` was measured in a second, shorter run on the same setup (commit `364a149`): its throughput is scaled per case
by the ratio of the two `tuned` runs, CPU per request is not scaled. In that run `tuned` with brotli on the fly was noisy
and `tuned_end` drifted 1–4%, so read its throughput as ±4%. Raw data: [2026-12-16/skiplog/](2026-12-16/skiplog/).

## Limits

- The generator and the target share one physical CPU (L3 cache, memory bandwidth) and other VMs run on the host:
  the % of `tuned` holds, absolute numbers are a guide only.
- No real network: traffic crosses a virtual bridge, with no internet latency or bandwidth limits.
- One machine size (2 vCPU). The top rate is a saturation test: static servers rarely run at 100% CPU, so CPU per
  request and latency at half load matter more in practice.
- Not measured: disk writes and log volume, HTTP/3, large files.

## Run it yourself

Scripts, configs and the host setup: [`scripts/bench`](../../scripts/bench/README.md). A full run takes about 1 h 45 min
on three hosts (target, load generator, proxy backend).
