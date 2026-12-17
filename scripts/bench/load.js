import http from "k6/http";
import { Rate } from "k6/metrics";

const origin = __ENV.ORIGIN;
const method = __ENV.METHOD || "GET";
const encoding = __ENV.ENCODING || "identity";
const body = __ENV.BODY_FILE ? open(__ENV.BODY_FILE) : null;
const headers = { "Accept-Encoding": encoding, "User-Agent": __ENV.UA };
if (body) headers["Content-Type"] = "application/json";

const files = __ENV.PATHS
  ? open(__ENV.PATHS)
      .split("\n")
      .filter(Boolean)
      .map((line) => {
        const [path, copies] = line.split("\t");
        return { url: origin + __ENV.PREFIX + path, copies: copies === "1" };
      })
  : [{ url: origin + __ENV.URLPATH, copies: false }];

const encoded = new Rate("encoded");
const readyCopy = new Rate("ready_copy");

const scenario =
  __ENV.RATE
    ? {
        executor: "constant-arrival-rate",
        rate: Number(__ENV.RATE),
        timeUnit: "1s",
        duration: `${__ENV.SECS}s`,
        preAllocatedVUs: Number(__ENV.VUS),
        maxVUs: Number(__ENV.VUS) * 4,
      }
    : { executor: "constant-vus", vus: Number(__ENV.VUS), duration: `${__ENV.SECS}s` };

export const options = {
  insecureSkipTLSVerify: true,
  noConnectionReuse: __ENV.NEWCONN === "1",
  discardResponseBodies: true,
  summaryTrendStats: ["med", "p(99)", "max"],
  scenarios: { load: scenario },
};

export default function () {
  const f = files[(__VU * 7919 + __ITER) % files.length];
  const res = http.request(method, f.url, body, { headers });
  if (f.copies && encoding !== "identity") {
    const enc = res.headers["Content-Encoding"] === encoding;
    encoded.add(enc);
    readyCopy.add(enc && res.headers["Content-Length"] !== undefined);
  }
}

export function handleSummary(data) {
  const m = data.metrics;
  const requests = m.http_reqs.values.count;
  return {
    stdout: JSON.stringify({
      requests,
      rps: m.http_reqs.values.rate,
      p50_ms: m.http_req_duration.values.med,
      p99_ms: m.http_req_duration.values["p(99)"],
      failed: m.http_req_failed.values.rate,
      dropped: m.dropped_iterations ? m.dropped_iterations.values.count : 0,
      kb_per_req: requests > 0 ? m.data_received.values.count / requests / 1024 : 0,
      mb_per_s: m.data_received.values.rate / 1048576,
      encoded: m.encoded ? m.encoded.values.rate : null,
      ready_copy: m.ready_copy ? m.ready_copy.values.rate : null,
    }),
  };
}
