import {
  getBackupSnapshotContents,
  getForeignBackupContents,
  listBackupSnapshotFiles,
  listBackupSnapshots,
  listForeignBackupFiles,
  planBackupRestore,
  planForeignBackupRestore,
  restoreBackup,
  restoreForeignBackup,
  type BackupFileList,
  type BackupItem,
  type BackupRestoreInput,
  type BackupRestorePlan,
  type BackupSet,
  type PanelRestoreSnapshot,
} from "@/api/gen";
import { withSudo } from "@/composables/sudo";
import { downloadBackup } from "./download";

export type RestoreSnapshot = { id: string; short_id: string; time: string };

export type RestoreBody = Omit<BackupRestoreInput, "storage" | "at"> & {
  instances?: Record<string, string>;
};

export type ForeignStart = {
  keys: string;
  access?: string;
  source: string;
  set: string;
  snapshots: PanelRestoreSnapshot[];
};

export type RestoreSource = {
  name: string;
  archive: boolean;
  foreign: boolean;
  snapshotsKey: unknown[];
  snapshots: () => Promise<RestoreSnapshot[]>;
  contentsKey: (snapshot: string) => unknown[];
  contents: (snapshot: string) => Promise<BackupItem[]>;
  filesKey: (snapshot: string, item: string, dir: string) => unknown[];
  files: (snapshot: string, item: string, dir: string) => Promise<BackupFileList>;
  planKey: (body: RestoreBody) => unknown[];
  plan: (body: RestoreBody) => Promise<BackupRestorePlan>;
  restore: (body: RestoreBody) => Promise<string>;
  download?: (snapshot: string, item: string, path: string) => Promise<void>;
  refresh: unknown[][];
};

export function setSource(set: BackupSet, storage: string, at?: string): RestoreSource {
  const id = set.id;
  return {
    name: set.name,
    archive: set.spec.format === "archive",
    foreign: false,
    snapshotsKey: ["backup-snapshots", id, storage, at],
    snapshots: async () =>
      (await listBackupSnapshots({ path: { id }, query: { storage, at } })).data.items,
    contentsKey: (snapshot) => ["backup-contents", id, storage, snapshot, at],
    contents: async (snapshot) =>
      (await getBackupSnapshotContents({ path: { id, snapshot }, query: { storage, at } })).data
        .items,
    filesKey: (snapshot, item, dir) => ["backup-files", id, storage, snapshot, item, dir, at],
    files: async (snapshot, item, dir) =>
      (
        await withSudo(() =>
          listBackupSnapshotFiles({
            path: { id, snapshot },
            query: { storage, item, path: dir || undefined, at },
          }),
        )
      ).data,
    planKey: (body) => ["backup-restore-plan", id, storage, at, body],
    plan: async (body) =>
      (await planBackupRestore({ path: { id }, body: { ...body, storage, at } })).data,
    restore: async (body) =>
      (await withSudo(() => restoreBackup({ path: { id }, body: { ...body, storage, at } }))).data
        .job_id ?? "",
    download: (snapshot, item, path) =>
      downloadBackup({ set: id, storage, snapshot, item, at, path }),
    refresh: [["backups"], ["backup-runs", id], ["backup-copies"]],
  };
}

export function foreignSource(f: ForeignStart): RestoreSource {
  const from = (snapshot: string) => ({
    keys: f.keys,
    access: f.access || undefined,
    source: f.source,
    snapshot,
  });
  return {
    name: f.set,
    archive: false,
    foreign: true,
    snapshotsKey: ["foreign-snapshots", f.source],
    snapshots: () => Promise.resolve(f.snapshots),
    contentsKey: (snapshot) => ["foreign-contents", f.source, snapshot],
    contents: async (snapshot) =>
      (await withSudo(() => getForeignBackupContents({ body: from(snapshot) }))).data.items,
    filesKey: (snapshot, item, dir) => ["foreign-files", f.source, snapshot, item, dir],
    files: async (snapshot, item, dir) =>
      (
        await withSudo(() =>
          listForeignBackupFiles({ body: { ...from(snapshot), item, path: dir || undefined } }),
        )
      ).data,
    planKey: (body) => ["foreign-restore-plan", f.source, body],
    plan: async (body) =>
      (await planForeignBackupRestore({ body: { ...from(body.snapshot), ...body } })).data,
    restore: async (body) =>
      (await withSudo(() => restoreForeignBackup({ body: { ...from(body.snapshot), ...body } })))
        .data.job_id,
    refresh: [["backup-copies"]],
  };
}
