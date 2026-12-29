const SECRET_KEY = "ingrest.session";
export const CSRF_HEADER = "X-CSRF-Token";
const UI_HEADER = "X-Ingrest-UI";
let csrfToken = "";

export function setCsrfToken(token: string) {
  csrfToken = token;
  try {
    if (token) localStorage.setItem(SECRET_KEY, token);
    else localStorage.removeItem(SECRET_KEY);
  } catch {
    return;
  }
}

export function getCsrfToken() {
  try {
    return localStorage.getItem(SECRET_KEY) || csrfToken;
  } catch {
    return csrfToken;
  }
}

export function sign(headers: Headers) {
  headers.set(UI_HEADER, "1");
  const token = getCsrfToken();
  if (token) headers.set(CSRF_HEADER, token);
  else headers.delete(CSRF_HEADER);
}

export function signedFetch(input: RequestInfo | URL, init?: RequestInit) {
  const req = new Request(input, init);
  if (new URL(req.url).origin === location.origin) sign(req.headers);
  return fetch(req);
}

export function socketProtocols() {
  return ["ingrest", `csrf.${getCsrfToken()}`];
}
