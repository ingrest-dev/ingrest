# Edge layers bench

Ingrest 0.2.4-dev at 364a149, 2 vCPU AMD Ryzen 7 (Zen 4), up to 4.9 GHz, kernel 6.12.121+deb13-amd64, Docker 29.10.2.
Edge image 4b7bd252b65a, site astro-starlight.tar.gz.

Everything is compared to `tuned`: nginx with a hand-tuned config on the same VM.
A `*` marks a noisy number (runs differ by over 5% or CPU steal over 1%): rerun before trusting it.

## Summary

Throughput of each mode in % of `tuned`, worst to best case.

- `skiplog`: 59% (Site files, brotli) to 71% (Site files, brotli on the fly)
- `tuned_end`: 98% (Site files, brotli) to 104% (Site files, brotli on the fly)

## Throughput

Max requests per second: `tuned` in RPS, the other modes in % of it (100 = as fast as tuned). Higher is better.

| Case | tuned, RPS | skiplog | tuned_end |
|---|---:|---:|---:|
| Static 1 KB, HTTP/2 | 31,747 | 63 | 99 |
| Site files, brotli | 18,099 | 59 | 98 |
| Site files, brotli on the fly | 6,040 | 71 | 104* |

## Latency

p50 / p99 in ms at a fixed rate: half of the `tuned` max. `overloaded`: the mode cannot keep up with that rate,
its latency is only queueing. Lower is better.

| Case | tuned | skiplog | tuned_end |
|---|---:|---:|---:|
| Static 1 KB, HTTP/2 | 0.7 / 18.9 | 2.1 / 29.8 | 0.7 / 18.5 |
| Site files, brotli | 0.3 / 11.9 | 1.5 / 26.4 | 0.2 / 9.4 |
| Site files, brotli on the fly | 0.6 / 5.1 | 1.3 / 19 | 0.6 / 4.7 |

## Edge CPU

CPU ms the web server spends per 1000 requests. Lower is better.

| Case | tuned | skiplog | tuned_end |
|---|---:|---:|---:|
| Static 1 KB, HTTP/2 | 32.2 | 83.6 | 34.1 |
| Site files, brotli | 58.7 | 172.7 | 60.3 |
| Site files, brotli on the fly | 320.8* | 460.7 | 318.3* |

## Panel CPU

CPU ms the Ingrest panel spends per 1000 requests, mostly reading the access log for Shield and analytics. Lower is better.

| Case | tuned | skiplog | tuned_end |
|---|---:|---:|---:|
| Static 1 KB, HTTP/2 | 0.1 | 8.2 | 0.1 |
| Site files, brotli | 0.1 | 3.2 | 0.1 |
| Site files, brotli on the fly | 0.2* | 2.3 | 0.2* |

## Checks

- Panel CPU (Shield reads the access log): 2.3-8.2 ms per 1000 requests in every Ingrest mode.
- Failed requests: none.
- Noisy cases: tuned Site files, brotli on the fly (spread 13%, steal 0.2%); tuned_end Site files, brotli on the fly (spread 8%, steal 0.3%).
- Drift: tuned_end off by over 3% (Static 1 KB, HTTP/2 99%, Site files, brotli 98%, Site files, brotli on the fly 104%): the run is void.

## Modes

- `tuned`: nginx from the same edge image, hand-written config with every optimisation but a proxy cache: the base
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
| tuned | s1k h2 | 31747 | 0 | 100 | 1.2 | 36 | - | - | 32.2 | 0.1 | 0.7 | 18.9 | 0 | 0.4 |
| skiplog | s1k h2 | 19927 | 1 | 63 | 1.3 | 25 | - | - | 83.6 | 8.2 | 2.1 | 29.8 | 0 | 0.3 |
| tuned_end | s1k h2 | 31465 | 1 | 99 | 1.2 | 35 | - | - | 34.1 | 0.1 | 0.7 | 18.5 | 0 | 0.3 |
| tuned | page-br h2 | 18099 | 4 | 100 | 11.8 | 209 | 100 | 100 | 58.7 | 0.1 | 0.3 | 11.9 | 0 | 0.5 |
| skiplog | page-br h2 | 10739 | 4 | 59 | 12 | 125 | 100 | 100 | 172.7 | 3.2 | 1.5 | 26.4 | 0 | 0.2 |
| tuned_end | page-br h2 | 17770 | 1 | 98 | 11.8 | 205 | 100 | 100 | 60.3 | 0.1 | 0.2 | 9.4 | 0 | 0.3 |
| tuned | fly-br h2 | 6040 | 13 | 100 | 12.8 | 75 | 100 | 0 | 320.8 | 0.2 | 0.6 | 5.1 | 0 | 0.2 |
| skiplog | fly-br h2 | 4292 | 0 | 71 | 12.9 | 54 | 100 | 0 | 460.7 | 2.3 | 1.3 | 19 | 0 | 0.2 |
| tuned_end | fly-br h2 | 6259 | 8 | 104 | 12.8 | 78 | 100 | 0 | 318.3 | 0.2 | 0.6 | 4.7 | 0 | 0.3 |

</details>
