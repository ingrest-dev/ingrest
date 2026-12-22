const KEY = "ingrest.panel-restore";
const TTL = 60 * 60 * 1000;

export interface PanelRestoreMark {
  at: number;
  account: string;
  set: string;
  setId: string;
  snapshot: string;
}

export function markPanelRestore(m: PanelRestoreMark) {
  try {
    sessionStorage.setItem(KEY, JSON.stringify(m));
  } catch {
    return;
  }
}

export function panelRestoreMark(now = Date.now()): PanelRestoreMark | null {
  try {
    const raw = sessionStorage.getItem(KEY);
    if (!raw) return null;
    const m = JSON.parse(raw) as PanelRestoreMark;
    if (typeof m?.at !== "number" || now - m.at > TTL) {
      sessionStorage.removeItem(KEY);
      return null;
    }
    return m;
  } catch {
    return null;
  }
}

export function clearPanelRestore() {
  try {
    sessionStorage.removeItem(KEY);
  } catch {
    return;
  }
}

export function backupPanelUrl(listen: string, entryPath: string, here: Location | URL = location) {
  const at = listen.lastIndexOf(":");
  const port = listen.slice(at + 1);
  let host = listen.slice(0, Math.max(at, 0)).replace(/^\[|\]$/g, "");
  if (/^127\.|^::1$|^localhost$/.test(host) || !/^\d+$/.test(port)) return "";
  if (!host || host === "0.0.0.0" || host === "::") host = here.hostname.replace(/^\[|\]$/g, "");
  const shown = host.includes(":") ? `[${host}]` : host;
  const path = entryPath && entryPath !== "/" ? entryPath.replace(/\/?$/, "/") : "/";
  return `${here.protocol}//${shown}${port ? `:${port}` : ""}${path}`;
}
