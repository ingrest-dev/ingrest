import { describe, expect, it } from "vite-plus/test";
import type { HostSwap } from "@/api/gen";
import {
  SWAP_CUSTOM,
  swapCanApply,
  swapInitialChoice,
  swapInitialSize,
  swapMaxMb,
  swapPresets,
  swapRecommendedMb,
  swapTooBig,
} from "./swap";

const MIB = 2 ** 20;
const RESERVE_MB = 512;

function host(memMb: number, freeMb: number, fileMb = 0): HostSwap {
  return {
    supported: true,
    managed: fileMb > 0,
    path: "/ingrest.swap",
    filesystem: "ext4",
    size: fileMb * MIB,
    disk_free: freeMb * MIB,
    max_size: (freeMb - RESERVE_MB) * MIB,
    mem_total: memMb * MIB,
    mem_available: (memMb / 2) * MIB,
    swap_total: fileMb * MIB,
    swap_used: 0,
    devices: [],
  };
}

describe("swap card", () => {
  it("does not call the created file too big when it took the free space", () => {
    const before = host(1974, 3589);
    const size = swapInitialSize(before);
    expect(size).toBe(2048);
    expect(swapCanApply(before, size)).toBe(true);

    const after = host(1974, 3589 - size, size);
    expect(swapMaxMb(after)).toBeLessThan(size);
    expect(swapInitialSize(after)).toBe(size);
    expect(swapInitialChoice(after)).toBe(size);
    expect(swapTooBig(after, size)).toBe(false);
    expect(swapCanApply(after, size)).toBe(false);
    expect(swapPresets(after)).toContain(size);
  });

  it("walks create, shrink, grow over the limit and remove", () => {
    let st = host(1974, 3589);
    expect(swapCanApply(st, 1024)).toBe(true);

    st = host(1974, 3589 - 1024, 1024);
    expect(swapTooBig(st, 1024)).toBe(false);
    expect(swapCanApply(st, 1024)).toBe(false);
    expect(swapCanApply(st, 2048)).toBe(true);
    expect(swapTooBig(st, 4096)).toBe(true);
    expect(swapCanApply(st, 4096)).toBe(false);

    st = host(1974, 3589);
    expect(swapInitialChoice(st)).toBe(2048);
    expect(swapCanApply(st, 2048)).toBe(true);
  });

  it("offers only what fits and keeps the current size", () => {
    expect(swapPresets(host(1974, 3589))).toEqual([512, 1024, 2048]);
    expect(swapPresets(host(1974, 1000))).toEqual([]);
    expect(swapPresets(host(1974, 1000, 4096))).toEqual([4096]);
  });

  it("recommends by memory, capped by the disk", () => {
    expect(swapRecommendedMb(host(512, 9000))).toBe(1024);
    expect(swapRecommendedMb(host(2048, 9000))).toBe(2048);
    expect(swapRecommendedMb(host(16384, 9000))).toBe(4096);
    expect(swapRecommendedMb(host(16384, 2000))).toBe(1024);
    expect(swapRecommendedMb(host(16384, 800))).toBe(0);
  });

  it("falls back to a custom size", () => {
    expect(swapInitialChoice(host(1974, 3589, 1500))).toBe(SWAP_CUSTOM);
    expect(swapInitialSize(host(1974, 3589, 1500))).toBe(1500);
    expect(swapInitialChoice(host(1974, 800))).toBe(SWAP_CUSTOM);
    expect(swapInitialSize(host(1974, 800))).toBe(288);
    expect(swapCanApply(host(1974, 3589), 64)).toBe(false);
  });
});
