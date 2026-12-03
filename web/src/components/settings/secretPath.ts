export const SECRET_PATH_RE = /^\/(?=[a-z-]*[A-Z0-9_])[A-Za-z0-9_-]{8,64}$/;

export function randomSecretPath(): string {
  const abc = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
  for (;;) {
    const bytes = crypto.getRandomValues(new Uint8Array(16));
    const path = "/" + Array.from(bytes, (b) => abc[b & 63]).join("");
    if (SECRET_PATH_RE.test(path)) return path;
  }
}
