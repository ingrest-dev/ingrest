import type { TFunction } from "i18next";
import type { PgInstance } from "@/api/gen";
import type { StatusTone } from "@/components/status";
import { isStandby, standbyTone } from "./pg";

export const stateTones: Record<PgInstance["state"], StatusTone> = {
  running: "ok",
  stopped: "off",
  missing: "err",
  unreachable: "err",
  unknown: "warn",
};

export type PgComponent = "pitr" | "pooler" | "replication";
export const pgComponents: PgComponent[] = ["pitr", "pooler", "replication"];

export function kindLine(t: TFunction, i: PgInstance) {
  return i.kind === "managed"
    ? t("postgres.card.managed", { runtime: "Docker", port: i.port })
    : t("postgres.card.external", { host: `${i.host}:${i.port}` });
}

export type PgNote = { text: string; tone: StatusTone };

export function instanceNote(t: TFunction, i: PgInstance): PgNote | null {
  if (i.state === "unreachable" || i.state === "missing" || i.state === "unknown")
    return { text: i.error || t(`postgres.state.${i.state}`), tone: "err" };
  if (i.fenced) return { text: t("postgres.repl.fencedNote"), tone: "warn" };
  if (i.state === "stopped") return { text: t("postgres.state.stopped"), tone: "off" };
  if (isStandby(i))
    return {
      text: t("postgres.repl.standbyOf", { primary: i.standby.primary_label }),
      tone: i.standby.state === "failed" ? "err" : "off",
    };
  return null;
}

export function componentAvailable(i: PgInstance, c: PgComponent) {
  if (i.kind !== "managed") return false;
  return c === "replication" || !isStandby(i);
}

export type PgComponentState = { tone: StatusTone; status: string; on: boolean };

export function componentState(t: TFunction, i: PgInstance, c: PgComponent): PgComponentState {
  if (c === "pitr") {
    const s = i.components?.pitr ?? "off";
    if (s === "failing") return { tone: "err", status: t("postgres.page.comp.failing"), on: true };
    if (s === "on") return { tone: "ok", status: t("postgres.page.comp.working"), on: true };
    return { tone: "off", status: t("postgres.page.comp.off"), on: false };
  }
  if (c === "pooler") {
    const s = i.components?.pooler ?? "off";
    const tones: Record<typeof s, StatusTone> = {
      running: "ok",
      stopped: "warn",
      missing: "err",
      unknown: "warn",
      off: "off",
    };
    return { tone: tones[s], status: t(`postgres.pooler.state.${s}`), on: s !== "off" };
  }
  if (isStandby(i)) {
    const s = i.standby;
    const key = s.state === "streaming" && s.receiver !== "streaming" ? "notConnected" : s.state;
    return { tone: standbyTone(s), status: t(`postgres.repl.standbyStates.${key}`), on: true };
  }
  if (i.replicas)
    return {
      tone: "ok",
      status: t("postgres.page.comp.replicas", { count: i.replicas }),
      on: true,
    };
  return { tone: "off", status: t("postgres.page.comp.noReplicas"), on: false };
}
