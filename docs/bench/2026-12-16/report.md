# Edge layers bench

Ingrest 0.2.4-dev at 21c4833, 2 vCPU AMD Ryzen 7 (Zen 4), up to 4.9 GHz, kernel 6.12.121+deb13-amd64, Docker 29.10.2.
Edge image 4b7bd252b65a, site astro-starlight.tar.gz.

Everything is compared to `tuned`: nginx with a hand-tuned config on the same VM.
A `*` marks a noisy number (runs differ by over 5% or CPU steal over 1%): rerun before trusting it.
`skiplog` comes from a second run on the same setup (commit `364a149`): its RPS is scaled per case by tuned of this run / tuned of that run; CPU per 1000 requests is not scaled.

## Summary

Throughput of each mode in % of `tuned`, worst to best case.

- `bare`: 98% (Proxy GET) to 102% (Site files, uncompressed)
- `defaults`: 73% (Static 1 KB, HTTP/2) to 95% (Static 1 KB, new TLS connection each)
- `perf`: 62% (Site files, brotli) to 128% (Proxy GET)
- `shield`: 62% (Site files, brotli) to 123% (Proxy GET)
- `waf1`: 9% (Proxy POST, 1 KB JSON) to 64% (Static 1 KB, HTTP/2)
- `waf2`: 7% (Proxy POST, 1 KB JSON) to 66% (Static 1 KB, HTTP/2)
- `skiplog`: 59% (Site files, brotli) to 71% (Site files, brotli on the fly)
- `tuned_end`: 99% (Site files, brotli) to 100% (Static 1 KB, HTTP/2)

## Throughput

Max requests per second: `tuned` in RPS, the other modes in % of it (100 = as fast as tuned). Higher is better.

| Case | tuned, RPS | bare | defaults | perf | shield | waf1 | waf2 | skiplog | tuned_end |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| Static 1 KB, HTTP/2 | 30,750 | 100 | 73 | 67 | 65 | 64 | 66 | 63 | 100 |
| Static 1 KB, HTTP/1.1 | 31,407 |  | 77 |  |  |  |  |  |  |
| Static 1 KB, new TLS connection each | 3,006 |  | 95 |  | 93 |  |  |  |  |
| Site files, uncompressed | 13,252 | 102 | 78 |  |  |  |  |  |  |
| Site files, brotli | 17,630 |  |  | 62 | 62 | 62 | 61 | 59 | 99 |
| Site files, zstd | 17,019 |  |  | 71 |  |  |  |  |  |
| Site files, gzip | 16,897 |  |  | 65 |  |  |  |  |  |
| Site files, brotli on the fly | 5,788 |  |  | 72 | 75 |  |  | 71 |  |
| Site files, zstd on the fly | 12,424 |  |  | 62 |  |  |  |  |  |
| Site files, gzip on the fly | 6,958 |  |  | 71 |  |  |  |  |  |
| Proxy GET | 21,969 | 98 | 86 | 128 | 123 | 14 | 10 |  |  |
| Proxy POST, 1 KB JSON | 15,433 | 101 | 91 | 91 | 90 | 9 | 7 |  |  |

## Latency

p50 / p99 in ms at a fixed rate: half of the `tuned` max. `overloaded`: the mode cannot keep up with that rate,
its latency is only queueing. Lower is better.

| Case | tuned | bare | defaults | perf | shield | waf1 | waf2 | skiplog | tuned_end |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| Static 1 KB, HTTP/2 | 0.6 / 17.1 | 0.5 / 18.6 | 1.3 / 26.2 | 1.6 / 29.9 | 1.7 / 29.2 | 1.8 / 30.1 | 1.7 / 27.1 | 2.1 / 29.8 | 0.6 / 18.9 |
| Static 1 KB, HTTP/1.1 | 0.6 / 17.7 |  | 1 / 24.9 |  |  |  |  |  |  |
| Static 1 KB, new TLS connection each | 0.2 / 2.4 |  | 0.3 / 3 |  | 0.3 / 2.5 |  |  |  |  |
| Site files, uncompressed | 0.3 / 9 | 0.3 / 7.1 | 0.4 / 19.6 |  |  |  |  |  |  |
| Site files, brotli | 0.2 / 9 |  |  | 1.7 / 45 | 1.9 / 46.4 | 2.1 / 47.3 | 2 / 55.6 | 1.5 / 26.4 | 0.3 / 10.3 |
| Site files, zstd | 0.3 / 9.8 |  |  | 0.6 / 38.5 |  |  |  |  |  |
| Site files, gzip | 0.2 / 10.2 |  |  | 0.9 / 39.6 |  |  |  |  |  |
| Site files, brotli on the fly | 0.6 / 6.2 |  |  | 1.4 / 22.3 | 1.1 / 21.2 |  |  | 1.3 / 19 |  |
| Site files, zstd on the fly | 0.3 / 4.6 |  |  | 1.7 / 54.5 |  |  |  |  |  |
| Site files, gzip on the fly | 0.6 / 4.7 |  |  | 1.3 / 28.7 |  |  |  |  |  |
| Proxy GET | 0.2 / 10.1 | 0.3 / 18.7 | 0.4 / 20.3 | 0.2 / 8.2 | 0.2 / 5.9 | overloaded | overloaded |  |  |
| Proxy POST, 1 KB JSON | 0.3 / 9.7 | 0.3 / 7.9 | 0.4 / 11.9 | 0.4 / 14.5 | 0.4 / 13.4 | overloaded | overloaded |  |  |

## Edge CPU

CPU ms the web server spends per 1000 requests. Lower is better.

| Case | tuned | bare | defaults | perf | shield | waf1 | waf2 | skiplog | tuned_end |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| Static 1 KB, HTTP/2 | 33 | 44.2 | 70.5 | 79.4 | 82.1 | 82.4 | 80.2 | 83.6 | 33.6 |
| Static 1 KB, HTTP/1.1 | 26.5 |  | 65.2 |  |  |  |  |  |  |
| Static 1 KB, new TLS connection each | 559.2 |  | 604 |  | 619.4 |  |  |  |  |
| Site files, uncompressed | 93.7 | 105.5 | 167.7 |  |  |  |  |  |  |
| Site files, brotli | 59.3 |  |  | 167.7 | 169.8 | 169.6 | 170.6 | 172.7 | 59.9 |
| Site files, zstd | 60.2 |  |  | 144.8 |  |  |  |  |  |
| Site files, gzip | 61.1 |  |  | 164.1 |  |  |  |  |  |
| Site files, brotli on the fly | 343.5 |  |  | 469.4 | 449 |  |  | 460.7 |  |
| Site files, zstd on the fly | 148.1 |  |  | 249.1 |  |  |  |  |  |
| Site files, gzip on the fly | 285.7 |  |  | 394.2 |  |  |  |  |  |
| Proxy GET | 47.7 | 51.5 | 71.3 | 52.3 | 54.7 | 661.7 | 880 |  |  |
| Proxy POST, 1 KB JSON | 75.3 | 79.9 | 101.2 | 101.4 | 103.8 | 1374.4 | 1935.8 |  |  |

## Panel CPU

CPU ms the Ingrest panel spends per 1000 requests, mostly reading the access log for Shield and analytics. Lower is better.

| Case | tuned | bare | defaults | perf | shield | waf1 | waf2 | skiplog | tuned_end |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| Static 1 KB, HTTP/2 | 0.1 | 0 | 8.7 | 8.5 | 9 | 9 | 8.6 | 8.2 | 0 |
| Static 1 KB, HTTP/1.1 | 0.1 |  | 9 |  |  |  |  |  |  |
| Static 1 KB, new TLS connection each | 0.4 |  | 10.7 |  | 10.3 |  |  |  |  |
| Site files, uncompressed | 0.1 | 0.1 | 10.8 |  |  |  |  |  |  |
| Site files, brotli | 0.1 |  |  | 9.1 | 9 | 9.8 | 9.6 | 3.2 | 0.1 |
| Site files, zstd | 0.1 |  |  | 9.6 |  |  |  |  |  |
| Site files, gzip | 0.1 |  |  | 9.2 |  |  |  |  |  |
| Site files, brotli on the fly | 0.2 |  |  | 8.4 | 8.3 |  |  | 2.3 |  |
| Site files, zstd on the fly | 0.1 |  |  | 7.8 |  |  |  |  |  |
| Site files, gzip on the fly | 0.1 |  |  | 8.9 |  |  |  |  |  |
| Proxy GET | 0.1 | 0.1 | 10.5 | 8.4 | 9.4 | 7.7 | 8.4 |  |  |
| Proxy POST, 1 KB JSON | 0.1 | 0.1 | 11.5 | 11.4 | 12.5 | 7.2 | 7.8 |  |  |

## Checks

- Panel CPU (Shield reads the access log): 2.3-12.5 ms per 1000 requests in every Ingrest mode.
- Failed requests: none.
- Noisy cases: none.
- Drift: tuned_end within 3% of tuned (100%, 99%), the run holds.

## Modes

- `tuned`: nginx from the same edge image, hand-written config with every optimisation but a proxy cache: the base
- `bare`: stock nginx image, plain config, no compression
- `defaults`: Ingrest sites as created: no compression, no cache, Shield off
- `perf`: Ingrest with compression, browser cache, proxy microcache, upstream keepalive
- `shield`: perf + Shield on (presets generic, wordpress-probes)
- `waf1`: shield + OWASP CRS, paranoia 1, blocking
- `waf2`: shield + OWASP CRS, paranoia 2, blocking
- `skiplog`: shield without the WAF, successful static file requests left out of the access log (`logs.skip_static`)
- `tuned_end`: tuned again at the end; over 3% off tuned means the host drifted and the run is void

Site files: every file of an Astro build in turn; `on the fly` files have no ready .br/.zst/.gz copies next to them.

## Limits

- Generator and target share one physical CPU (L3 cache, memory bandwidth) and other VMs run on the host: the % of `tuned` holds, absolute RPS are a guide only.
- No real network: traffic crosses a virtual bridge on the host, with no internet latency or bandwidth limits.
- One machine size (2 vCPU). Max RPS is a saturation test; real static servers rarely run at 100% CPU, so per-request CPU and the latency at half load matter more.
- Proxy GET above 100% in `perf` and later modes is the Ingrest microcache against a `tuned` without a proxy cache, not a faster server.
- Not measured: disk writes and log volume, HTTP/3, large files.

<details><summary>All numbers</summary>

| Mode | Case | RPS | Spread % | vs tuned % | KB/req | MB/s | Encoded % | Ready copy % | Edge CPU ms/1k | Panel CPU ms/1k | p50 ms | p99 ms | Failed | Steal % |
|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| tuned | s1k h2 | 30750 | 1 | 100 | 1.2 | 35 | - | - | 33 | 0.1 | 0.6 | 17.1 | 0 | 0.4 |
| bare | s1k h2 | 30781 | 1 | 100 | 1.1 | 35 | - | - | 44.2 | 0 | 0.5 | 18.6 | 0 | 0.1 |
| defaults | s1k h2 | 22439 | 3 | 73 | 1.2 | 27 | - | - | 70.5 | 8.7 | 1.3 | 26.2 | 0 | 0.4 |
| perf | s1k h2 | 20480 | 0 | 67 | 1.3 | 26 | - | - | 79.4 | 8.5 | 1.6 | 29.9 | 0 | 0.3 |
| shield | s1k h2 | 20083 | 1 | 65 | 1.3 | 25 | - | - | 82.1 | 9 | 1.7 | 29.2 | 0 | 0.2 |
| waf1 | s1k h2 | 19807 | 5 | 64 | 1.3 | 25 | - | - | 82.4 | 9 | 1.8 | 30.1 | 0 | 0.2 |
| waf2 | s1k h2 | 20433 | 0 | 66 | 1.3 | 26 | - | - | 80.2 | 8.6 | 1.7 | 27.1 | 0 | 0.1 |
| skiplog | s1k h2 | 19301 | 1 | 63 | 1.3 | 25 | - | - | 83.6 | 8.2 | 2.1 | 29.8 | 0 | 0.3 |
| tuned_end | s1k h2 | 30761 | 1 | 100 | 1.2 | 35 | - | - | 33.6 | 0 | 0.6 | 18.9 | 0 | 0.1 |
| tuned | s1k h1 | 31407 | 2 | 100 | 1.3 | 39 | - | - | 26.5 | 0.1 | 0.6 | 17.7 | 0 | 0.2 |
| defaults | s1k h1 | 24076 | 1 | 77 | 1.4 | 32 | - | - | 65.2 | 9 | 1 | 24.9 | 0 | 0.3 |
| tuned | s1k newconn | 3006 | 1 | 100 | 3.3 | 10 | - | - | 559.2 | 0.4 | 0.2 | 2.4 | 0 | 0.3 |
| defaults | s1k newconn | 2853 | 1 | 95 | 3.4 | 10 | - | - | 604 | 10.7 | 0.3 | 3 | 0 | 0.4 |
| shield | s1k newconn | 2811 | 2 | 93 | 3.5 | 10 | - | - | 619.4 | 10.3 | 0.3 | 2.5 | 0 | 0.2 |
| tuned | page-id h2 | 13252 | 1 | 100 | 30.1 | 390 | - | - | 93.7 | 0.1 | 0.3 | 9 | 0 | 0.5 |
| bare | page-id h2 | 13513 | 0 | 102 | 30.1 | 397 | - | - | 105.5 | 0.1 | 0.3 | 7.1 | 0 | 0.4 |
| defaults | page-id h2 | 10365 | 3 | 78 | 30.2 | 305 | - | - | 167.7 | 10.8 | 0.4 | 19.6 | 0 | 0.3 |
| tuned | page-br h2 | 17630 | 1 | 100 | 11.8 | 204 | 100 | 100 | 59.3 | 0.1 | 0.2 | 9 | 0 | 0.2 |
| perf | page-br h2 | 10958 | 2 | 62 | 12 | 128 | 100 | 100 | 167.7 | 9.1 | 1.7 | 45 | 0 | 0.2 |
| shield | page-br h2 | 10855 | 5 | 62 | 12 | 127 | 100 | 100 | 169.8 | 9 | 1.9 | 46.4 | 0 | 0.1 |
| waf1 | page-br h2 | 10869 | 2 | 62 | 12 | 127 | 100 | 100 | 169.6 | 9.8 | 2.1 | 47.3 | 0 | 0.2 |
| waf2 | page-br h2 | 10687 | 2 | 61 | 12 | 125 | 100 | 100 | 170.6 | 9.6 | 2 | 55.6 | 0 | 0.2 |
| skiplog | page-br h2 | 10461 | 4 | 59 | 12 | 125 | 100 | 100 | 172.7 | 3.2 | 1.5 | 26.4 | 0 | 0.2 |
| tuned_end | page-br h2 | 17440 | 1 | 99 | 11.8 | 202 | 100 | 100 | 59.9 | 0.1 | 0.3 | 10.3 | 0 | 0.2 |
| tuned | page-zstd h2 | 17019 | 1 | 100 | 12.3 | 204 | 100 | 100 | 60.2 | 0.1 | 0.3 | 9.8 | 0 | 0.5 |
| perf | page-zstd h2 | 12050 | 3 | 71 | 12.4 | 146 | 100 | 100 | 144.8 | 9.6 | 0.6 | 38.5 | 0 | 0.2 |
| tuned | page-gzip h2 | 16897 | 1 | 100 | 12.7 | 210 | 100 | 100 | 61.1 | 0.1 | 0.2 | 10.2 | 0 | 0.4 |
| perf | page-gzip h2 | 10986 | 4 | 65 | 12.9 | 138 | 100 | 100 | 164.1 | 9.2 | 0.9 | 39.6 | 0 | 0.3 |
| tuned | fly-br h2 | 5788 | 1 | 100 | 12.8 | 72 | 100 | 0 | 343.5 | 0.2 | 0.6 | 6.2 | 0 | 0.1 |
| perf | fly-br h2 | 4171 | 1 | 72 | 12.9 | 53 | 100 | 0 | 469.4 | 8.4 | 1.4 | 22.3 | 0 | 0.3 |
| shield | fly-br h2 | 4348 | 1 | 75 | 12.9 | 55 | 100 | 0 | 449 | 8.3 | 1.1 | 21.2 | 0 | 0.1 |
| skiplog | fly-br h2 | 4113 | 0 | 71 | 12.9 | 54 | 100 | 0 | 460.7 | 2.3 | 1.3 | 19 | 0 | 0.2 |
| tuned | fly-zstd h2 | 12424 | 4 | 100 | 13.1 | 159 | 100 | 0 | 148.1 | 0.1 | 0.3 | 4.6 | 0 | 0.3 |
| perf | fly-zstd h2 | 7690 | 2 | 62 | 13.2 | 99 | 100 | 0 | 249.1 | 7.8 | 1.7 | 54.5 | 0 | 0.2 |
| tuned | fly-gzip h2 | 6958 | 1 | 100 | 13 | 88 | 100 | 0 | 285.7 | 0.1 | 0.6 | 4.7 | 0 | 0.2 |
| perf | fly-gzip h2 | 4947 | 1 | 71 | 13.1 | 63 | 100 | 0 | 394.2 | 8.9 | 1.3 | 28.7 | 0 | 0.2 |
| tuned | proxy h2 | 21969 | 1 | 100 | 0.1 | 2 | - | - | 47.7 | 0.1 | 0.2 | 10.1 | 0 | 0.2 |
| bare | proxy h2 | 21632 | 3 | 98 | 0.1 | 2 | - | - | 51.5 | 0.1 | 0.3 | 18.7 | 0 | 0.2 |
| defaults | proxy h2 | 18987 | 3 | 86 | 0.2 | 3 | - | - | 71.3 | 10.5 | 0.4 | 20.3 | 0 | 0.4 |
| perf | proxy h2 | 28011 | 0 | 128 | 0.2 | 5 | - | - | 52.3 | 8.4 | 0.2 | 8.2 | 0 | 0.4 |
| shield | proxy h2 | 26971 | 5 | 123 | 0.2 | 5 | - | - | 54.7 | 9.4 | 0.2 | 5.9 | 0 | 0.2 |
| waf1 | proxy h2 | 2979 | 0 | 14 | 0.2 | 1 | - | - | 661.7 | 7.7 | 84.2 | 107.5 | 0 | 0 |
| waf2 | proxy h2 | 2242 | 2 | 10 | 0.2 | 0 | - | - | 880 | 8.4 | 111.3 | 138.1 | 0 | 0 |
| tuned | post h2 | 15433 | 2 | 100 | 0.1 | 2 | - | - | 75.3 | 0.1 | 0.3 | 9.7 | 0 | 0.3 |
| bare | post h2 | 15559 | 1 | 101 | 0.1 | 2 | - | - | 79.9 | 0.1 | 0.3 | 7.9 | 0 | 0.5 |
| defaults | post h2 | 14103 | 0 | 91 | 0.2 | 3 | - | - | 101.2 | 11.5 | 0.4 | 11.9 | 0 | 0.4 |
| perf | post h2 | 14025 | 2 | 91 | 0.2 | 3 | - | - | 101.4 | 11.4 | 0.4 | 14.5 | 0 | 0.4 |
| shield | post h2 | 13956 | 2 | 90 | 0.2 | 3 | - | - | 103.8 | 12.5 | 0.4 | 13.4 | 0 | 0.2 |
| waf1 | post h2 | 1440 | 1 | 9 | 0.2 | 0 | - | - | 1374.4 | 7.2 | 166 | 354.9 | 0 | 0 |
| waf2 | post h2 | 1027 | 1 | 7 | 0.2 | 0 | - | - | 1935.8 | 7.8 | 231.8 | 363.2 | 0 | 0 |

</details>
