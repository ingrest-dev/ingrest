import {
  startAuthentication,
  startRegistration,
  type PublicKeyCredentialCreationOptionsJSON,
  type PublicKeyCredentialRequestOptionsJSON,
} from "@simplewebauthn/browser";

interface Wrapped<T> {
  publicKey: T;
}

export async function passkeyAssertion(options: unknown): Promise<Record<string, unknown>> {
  const opts = (options as Wrapped<PublicKeyCredentialRequestOptionsJSON>).publicKey;
  const res = await startAuthentication({ optionsJSON: opts });
  return res as unknown as Record<string, unknown>;
}

export async function passkeyRegistration(options: unknown): Promise<Record<string, unknown>> {
  const opts = (options as Wrapped<PublicKeyCredentialCreationOptionsJSON>).publicKey;
  const res = await startRegistration({ optionsJSON: opts });
  return res as unknown as Record<string, unknown>;
}
