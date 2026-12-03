import { describe, expect, it } from "vite-plus/test";
import {
  forwardErrors,
  forwardKey,
  forwardTarget,
  toForward,
  toForwardDraft,
  type ForwardDraft,
} from "./fw";

const t = (key: string) => key;
const form = (over: Partial<Parameters<typeof forwardErrors>[0]> = {}) => ({
  port: 8080,
  targetPort: 80,
  targetAddr: "",
  iface: "",
  comment: "",
  remote: false,
  ...over,
});

describe("forward drafts", () => {
  it("survives an edit round trip without looking changed", () => {
    const f = { id: "a", protocol: "tcp" as const, port: 8080, target_port: 80 };
    expect(forwardKey(toForward(toForwardDraft(f)))).toBe(forwardKey(f));
    const r = { ...f, interface: "eth0", target_addr: "10.0.0.2", comment: "x", disabled: true };
    expect(forwardKey(toForward(toForwardDraft(r)))).toBe(forwardKey(r));
  });

  it("notices each changed field", () => {
    const base: ForwardDraft = toForwardDraft({
      id: "a",
      protocol: "tcp",
      port: 1,
      target_port: 2,
    });
    const key = forwardKey(toForward(base));
    for (const change of [
      { port: 3 },
      { targetPort: 3 },
      { targetAddr: "10.0.0.1" },
      { iface: "eth0" },
      { protocol: "udp" as const },
      { disabled: true },
      { comment: "x" },
    ])
      expect(forwardKey(toForward({ ...base, ...change }))).not.toBe(key);
  });

  it("shows the target", () => {
    expect(forwardTarget({ targetAddr: "", targetPort: 80 })).toBe(":80");
    expect(forwardTarget({ targetAddr: "10.0.0.2", targetPort: 80 })).toBe("10.0.0.2:80");
    expect(forwardTarget({ targetAddr: "fd00::1", targetPort: 80 })).toBe("[fd00::1]:80");
  });

  it("checks the form", () => {
    expect(forwardErrors(form(), t)).toEqual({});
    expect(forwardErrors(form({ port: 70000 }), t).port).toBeTruthy();
    expect(forwardErrors(form({ targetPort: 8080 }), t).target_port).toBeTruthy();
    expect(
      forwardErrors(form({ targetPort: 8080, remote: true, targetAddr: "10.0.0.1" }), t),
    ).toEqual({});
    expect(forwardErrors(form({ iface: "bad name" }), t).interface).toBeTruthy();
    expect(forwardErrors(form(), t, { target_addr: "refused" }).target_addr).toBe("refused");
  });
});
