import type { HostSwap } from "@/api/gen";

export const SWAP_MIN_MB = 128;
export const SWAP_CUSTOM = "custom";

const PRESETS_MB = [512, 1024, 2048, 4096];
const MIB = 2 ** 20;

export type SwapChoice = number | typeof SWAP_CUSTOM;

function swapCurrentMb(st: HostSwap): number {
  return st.managed ? Math.round(st.size / MIB) : 0;
}

export function swapMaxMb(st: HostSwap): number {
  return Math.floor(st.max_size / MIB);
}

export function swapPresets(st: HostSwap): number[] {
  const max = swapMaxMb(st);
  const current = swapCurrentMb(st);
  return PRESETS_MB.filter((mb) => mb <= max || mb === current);
}

export function swapRecommendedMb(st: HostSwap): number {
  const mem = st.mem_total / MIB;
  const wanted = mem <= 1536 ? 1024 : mem <= 3072 ? 2048 : 4096;
  const fits = PRESETS_MB.filter((mb) => mb <= Math.min(wanted, swapMaxMb(st)));
  return fits.at(-1) ?? 0;
}

export function swapInitialChoice(st: HostSwap): SwapChoice {
  const current = swapCurrentMb(st);
  if (current) return PRESETS_MB.includes(current) ? current : SWAP_CUSTOM;
  return swapRecommendedMb(st) || SWAP_CUSTOM;
}

export function swapInitialSize(st: HostSwap): number {
  return swapCurrentMb(st) || swapRecommendedMb(st) || swapMaxMb(st);
}

export function swapTooBig(st: HostSwap, sizeMb: number): boolean {
  return sizeMb !== swapCurrentMb(st) && sizeMb > swapMaxMb(st);
}

export function swapCanApply(st: HostSwap, sizeMb: number): boolean {
  return sizeMb >= SWAP_MIN_MB && sizeMb !== swapCurrentMb(st) && !swapTooBig(st, sizeMb);
}
