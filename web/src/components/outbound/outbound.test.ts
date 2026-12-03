import { describe, expect, it } from "vite-plus/test";
import { containerWorkload, dnsHashes, policyBlock, waitsForRestart } from "./outbound";

describe("allowlist save", () => {
  it("walks a policy through switches and modes", () => {
    expect(policyBlock("report", false, false, false)).toBe("needBoth");
    expect(policyBlock("enforce", false, false, false)).toBe("needBoth");
    expect(policyBlock("off", false, false, false)).toBe("needBoth");

    expect(policyBlock("report", false, true, true)).toBe("");
    expect(policyBlock("enforce", false, true, true)).toBe("pendingStart");
    expect(policyBlock("enforce", false, true, false)).toBe("");

    expect(policyBlock("report", true, false, false)).toBe("needBoth");
    expect(policyBlock("off", true, false, false)).toBe("");
    expect(policyBlock("off", true, true, true)).toBe("");
  });

  it("sends only the DNS tabs to the DNS page", () => {
    expect(dnsHashes).toEqual(["#names", "#rules", "#queries"]);
    expect(dnsHashes).not.toContain("#destinations");
    expect(dnsHashes).not.toContain("#workloads");
  });
});

describe("container workload", () => {
  it("names a rootless container for connections and its user for DNS only", () => {
    const rl = { name: "app", runtime: "docker@alice", labels: {} };
    expect(containerWorkload(rl, true)).toBe("rootless:alice/app");
    expect(containerWorkload(rl, false)).toBe("rootless:alice");
    const svc = {
      name: "shop-web-1",
      runtime: "docker",
      labels: {
        "com.docker.compose.project": "shop",
        "com.docker.compose.service": "web",
      },
    };
    expect(containerWorkload(svc, true)).toBe("stack:shop/web");
    expect(containerWorkload(svc, false)).toBe("stack:shop/web");
    expect(containerWorkload({ name: "wp", runtime: "docker", labels: {} }, false)).toBe(
      "container:wp",
    );
    const hostNet = { name: "agent", runtime: "docker", labels: {}, host_network: true };
    expect(containerWorkload(hostNet, true)).toBe("host");
    expect(containerWorkload({ ...rl, host_network: true }, true)).toBe("rootless:alice/app");
  });
});

describe("restart hint", () => {
  it("finds a pending rootless container under its connection workload", () => {
    const pending = [
      { name: "app", workload: "rootless:alice" },
      { name: "shop-web-1", workload: "stack:shop/web" },
    ];
    expect(waitsForRestart(pending, "rootless:alice/app")).toBe(true);
    expect(waitsForRestart(pending, "rootless:alice")).toBe(true);
    expect(waitsForRestart(pending, "rootless:alice/db")).toBe(false);
    expect(waitsForRestart(pending, "stack:shop/web")).toBe(true);
    expect(waitsForRestart(pending, "stack:shop/web/shop-web-1")).toBe(false);
  });
});
