def med: sort | .[length / 2 | floor];
def spread: if length > 1 then ((max - min) * 100 / (add / length) | round) else 0 end;
def r1: . * 10 | round / 10;
def pct: if . == null then "-" else . * 100 | round end;
def thou: tostring as $s | ($s | length) as $n
  | [range(0; $n) as $i | (if $i > 0 and ($n - $i) % 3 == 0 then "," else "" end) + $s[$i:$i + 1]] | join("");
def cases: [
  ["s1k h2", "Static 1 KB, HTTP/2"],
  ["s1k h1", "Static 1 KB, HTTP/1.1"],
  ["s1k newconn", "Static 1 KB, new TLS connection each"],
  ["page-id h2", "Site files, uncompressed"],
  ["page-br h2", "Site files, brotli"],
  ["page-zstd h2", "Site files, zstd"],
  ["page-gzip h2", "Site files, gzip"],
  ["fly-br h2", "Site files, brotli on the fly"],
  ["fly-zstd h2", "Site files, zstd on the fly"],
  ["fly-gzip h2", "Site files, gzip on the fly"],
  ["proxy h2", "Proxy GET"],
  ["post h2", "Proxy POST, 1 KB JSON"]];
def title: . as $k | (cases | map(select(.[0] == $k)) | first // [$k, $k])[1];
def order: . as $k | (cases | map(.[0]) | index($k)) // 99;
def modeinfo: {
  tuned: "nginx from the same edge image, hand-written config with every optimisation but a proxy cache: the base",
  bare: "stock nginx image, plain config, no compression",
  defaults: "Ingrest sites as created: no compression, no cache, Shield off",
  perf: "Ingrest with compression, browser cache, proxy microcache, upstream keepalive",
  shield: "perf + Shield on (presets generic, wordpress-probes)",
  waf1: "shield + OWASP CRS, paranoia 1, blocking",
  waf2: "shield + OWASP CRS, paranoia 2, blocking",
  skiplog: "shield without the WAF, successful static file requests left out of the access log (`logs.skip_static`)",
  tuned_end: "tuned again at the end; over 3% off tuned means the host drifted and the run is void"};

($target | split("\n") | map(select(length > 0))) as $t
| (map(select(.mode == $base and .loop == "closed")) | group_by([.scenario, .transport])
   | map({key: "\(.[0].scenario) \(.[0].transport)", value: (map(.rps) | med)}) | from_entries) as $ref
| (group_by([.mode, .scenario, .transport]) | map(
    (map(select(.loop == "closed"))) as $c | (map(select(.loop == "open")) | first) as $o |
    "\(.[0].scenario) \(.[0].transport)" as $case |
    {mode: .[0].mode, case: $case,
     rps: ($c | map(.rps) | med | round), spread: ($c | map(.rps) | spread),
     rel: ($ref[$case] as $b | if $b then ($c | map(.rps) | med) * 100 / $b | round else null end),
     kb: ($c | map(.kb_per_req // 0) | med | r1), mbs: ($c | map(.mb_per_s // 0) | med | round),
     enc: ($c | map(.encoded) | first | pct), copy: ($c | map(.ready_copy) | first | pct),
     cpu: ($c | map(.cpu_ms_per_1k) | med | r1), panel: ($c | map(.panel_ms_per_1k) | med | r1),
     p50: ($o.p50_ms // null | if . then r1 else null end), p99: ($o.p99_ms // null | if . then r1 else null end),
     over: (if $o then $o.dropped > ($o.requests + $o.dropped) * 0.1 else false end),
     failed: ([.[].failed] | max), steal: ([.[].steal_pct] | max | r1)}
    | .noisy = (.spread > 5 or .steal > 1)) | sort_by((.case | order), (.mode as $m | $modes | split(" ") | index($m)))) as $rows
| ($rows | map(.mode) | unique) as $present
| ($modes | split(" ") | map(select(. as $m | $present | index($m)))) as $cols
| ($rows | map(.case) | unique | sort_by(order)) as $keys
| def at($k; $m): $rows | map(select(.case == $k and .mode == $m)) | first;
  def table(f; $first):
    "| Case | \($cols | map(if . == $base and $first != "" then "\(.), \($first)" else . end) | join(" | ")) |",
    "|---|\($cols | map("---:") | join("|"))|",
    ($keys[] as $k | "| \($k | title) | \($cols | map(at($k; .) as $r | if $r then ($r | f) else "" end) | join(" | ")) |");
"# Edge layers bench",
"",
"Ingrest \($t[0]), \($t[2]) vCPU \($t[3] | sub("^model name\\s*:\\s*"; "")), kernel \($t[1]), Docker \($t[5]).",
"Edge image \($t[6] | sub(".*sha256:"; "") | .[0:12]), site \($t[7] | split(" ")[0]).",
"",
"Everything is compared to `\($base)`: nginx with a hand-tuned config on the same VM.",
"A `*` marks a noisy number (runs differ by over 5% or CPU steal over 1%): rerun before trusting it.",
(map(.note // empty) | unique | .[]),
"",
"## Summary",
"",
"Throughput of each mode in % of `\($base)`, worst to best case.",
"",
($cols[] | select(. != $base) as $m | ($rows | map(select(.mode == $m and .rel != null))) as $r
 | ($r | min_by(.rel)) as $lo | ($r | max_by(.rel)) as $hi
 | "- `\($m)`: \($lo.rel)% (\($lo.case | title)) to \($hi.rel)% (\($hi.case | title))"),
"",
"## Throughput",
"",
"Max requests per second: `\($base)` in RPS, the other modes in % of it (100 = as fast as \($base)). Higher is better.",
"",
table(if .mode == $base then (.rps | thou) elif .noisy then "\(.rel)*" else "\(.rel)" end; "RPS"),
"",
"## Latency",
"",
"p50 / p99 in ms at a fixed rate: half of the `\($base)` max. `overloaded`: the mode cannot keep up with that rate,",
"its latency is only queueing. Lower is better.",
"",
table(if .over then "overloaded" elif .p50 then "\(.p50) / \(.p99)" else "" end; ""),
"",
"## Edge CPU",
"",
"CPU ms the web server spends per 1000 requests. Lower is better.",
"",
table(if .noisy then "\(.cpu)*" else "\(.cpu)" end; ""),
"",
"## Panel CPU",
"",
"CPU ms the Ingrest panel spends per 1000 requests, mostly reading the access log for Shield and analytics. Lower is better.",
"",
table(if .noisy then "\(.panel)*" else "\(.panel)" end; ""),
"",
"## Checks",
"",
(($rows | map(select(.mode as $m | ["tuned", "bare", "tuned_end", $base] | index($m) | not) | .panel)) as $p
 | if ($p | length) > 0 then "- Panel CPU (Shield reads the access log): \($p | min)-\($p | max) ms per 1000 requests in every Ingrest mode." else empty end),
(($rows | map(select(.failed > 0))) as $f
 | if ($f | length) == 0 then "- Failed requests: none."
   else "- Failed requests (a Shield rule or limit answered instead of the site): \($f | map("\(.mode) \(.case | title) \(.failed)") | join(", "))." end),
(($rows | map(select(.noisy))) as $n
 | if ($n | length) == 0 then "- Noisy cases: none."
   else "- Noisy cases: \($n | map("\(.mode) \(.case | title) (spread \(.spread)%, steal \(.steal)%)") | join("; "))." end),
(($rows | map(select(.mode == "tuned_end"))) as $e
 | if ($e | length) == 0 then empty
   elif ($e | all(.rel >= 97 and .rel <= 103)) then "- Drift: tuned_end within 3% of tuned (\($e | map("\(.rel)%") | join(", "))), the run holds."
   else "- Drift: tuned_end off by over 3% (\($e | map("\(.case | title) \(.rel)%") | join(", "))): the run is void." end),
"",
"## Modes",
"",
($cols[] | "- `\(.)`: \(modeinfo[.] // "")"),
"",
"Site files: every file of an Astro build in turn; `on the fly` files have no ready .br/.zst/.gz copies next to them.",
"",
"## Limits",
"",
"- Generator and target share one physical CPU (L3 cache, memory bandwidth) and other VMs run on the host: the % of `tuned` holds, absolute RPS are a guide only.",
"- No real network: traffic crosses a virtual bridge on the host, with no internet latency or bandwidth limits.",
"- One machine size (\($t[2]) vCPU). Max RPS is a saturation test; real static servers rarely run at 100% CPU, so per-request CPU and the latency at half load matter more.",
"- Proxy GET above 100% in `perf` and later modes is the Ingrest microcache against a `tuned` without a proxy cache, not a faster server.",
"- Not measured: disk writes and log volume, HTTP/3, large files.",
"",
"<details><summary>All numbers</summary>",
"",
"| Mode | Case | RPS | Spread % | vs \($base) % | KB/req | MB/s | Encoded % | Ready copy % | Edge CPU ms/1k | Panel CPU ms/1k | p50 ms | p99 ms | Failed | Steal % |",
"|---|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|---:|",
($rows[] | "| \(.mode) | \(.case) | \(.rps) | \(.spread) | \(.rel // "-") | \(.kb) | \(.mbs) | \(.enc) | \(.copy) | \(.cpu) | \(.panel) | \(.p50 // "-") | \(.p99 // "-") | \(.failed) | \(.steal) |"),
"",
"</details>"
