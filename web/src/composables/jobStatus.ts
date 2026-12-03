import type { StatusTone } from "@/components/status";

export const finishedStatuses = new Set(["succeeded", "failed", "canceled"]);

export const jobTones: Record<string, StatusTone> = {
  queued: "off",
  running: "busy",
  succeeded: "ok",
  failed: "err",
  canceled: "off",
};
