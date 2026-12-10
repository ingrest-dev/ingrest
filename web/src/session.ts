import { setCsrfToken } from "@/api/http";
import { getAuthStatus } from "@/api/gen";
import { clearPersisted } from "@/composables/persist";
import { createStore, useStore } from "@/lib/store";
import { queryClient } from "@/queryClient";

export interface Session {
  loaded: boolean;
  setupRequired: boolean;
  authenticated: boolean;
  passkeysEnabled: boolean;
  passkeyDomain: string;
  totpEnabled: boolean;
  passkeyRequired: boolean;
  sudoTimeout: number;
  insecure2fa: boolean;
  sudoUntil: number;
  unreachable: boolean;
}

const sessionStore = createStore<Session>({
  loaded: false,
  setupRequired: false,
  authenticated: false,
  passkeysEnabled: false,
  passkeyDomain: "",
  totpEnabled: false,
  passkeyRequired: false,
  sudoTimeout: 0,
  insecure2fa: false,
  sudoUntil: 0,
  unreachable: false,
});

export function session() {
  return sessionStore.get();
}

export function updateSession(patch: Partial<Session>) {
  sessionStore.set((s) => ({ ...s, ...patch }));
}

export function useSession() {
  return useStore(sessionStore);
}

export function onPasskeyOrigin(origins: string[] | undefined, origin = location.origin) {
  return !!origins?.some((o) => URL.parse(o)?.origin === origin);
}

export async function refreshSession() {
  const { data } = await getAuthStatus();
  if (!data.authenticated) clearPersisted();
  setCsrfToken(data.csrf_token ?? "");
  updateSession({
    setupRequired: data.setup_required,
    authenticated: data.authenticated,
    passkeysEnabled: data.passkeys_enabled && onPasskeyOrigin(data.passkey_origins),
    passkeyDomain: data.passkey_domain ?? "",
    totpEnabled: !!data.totp_enabled,
    passkeyRequired: !!data.passkey_required,
    sudoTimeout: data.sudo_timeout ?? 0,
    insecure2fa: !!data.insecure_skip_2fa,
    sudoUntil: data.sudo_until ? Date.parse(data.sudo_until) : 0,
    loaded: true,
  });
}

export function signedIn(csrf: string) {
  setCsrfToken(csrf);
  updateSession({ authenticated: true, setupRequired: false });
  return refreshSession().catch(() => undefined);
}

export function signedOut() {
  clearPersisted();
  queryClient.clear();
  setCsrfToken("");
  updateSession({ authenticated: false, sudoUntil: 0 });
}
