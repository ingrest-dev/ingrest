export interface StoredEnvRow {
  key: string;
  value: string;
  secret: boolean;
  stored: boolean;
}

export function storedEnvInput(rows: StoredEnvRow[]) {
  return rows
    .filter((e) => e.key.trim())
    .map((e) =>
      e.stored && !e.value
        ? { key: e.key.trim(), secret: e.secret }
        : { key: e.key.trim(), value: e.value, secret: e.secret },
    );
}
