import { afterEach, expect, it, vi } from "vite-plus/test";
import { listNodes, login } from "@/api/gen";
import { getCsrfToken, setCsrfToken, signedFetch, socketProtocols } from "@/api/csrf";
import "@/api/http";
import { startDownload } from "@/composables/download";
import { LOCAL_NODE, setCurrentNode } from "@/composables/node";
import { refreshSession, session, signedIn, signedOut } from "@/session";

const seen: { url: string; secret: string | null; ui: string | null; body: string }[] = [];

function serve(answer: (url: URL) => unknown) {
  seen.length = 0;
  vi.stubGlobal("fetch", async (req: Request) => {
    seen.push({
      url: req.url,
      secret: req.headers.get("X-CSRF-Token"),
      ui: req.headers.get("X-Ingrest-UI"),
      body: req.method === "GET" ? "" : await req.text(),
    });
    return Response.json(answer(new URL(req.url)));
  });
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  setCsrfToken("");
  setCurrentNode(LOCAL_NODE);
});

it("sign-in keeps the secret for reloads and other tabs and sends it with reads", async () => {
  serve(() => ({ setup_required: false, authenticated: true, items: [] }));
  await signedIn("s1");
  expect(localStorage.getItem("ingrest.session")).toBe("s1");
  await refreshSession();
  await listNodes();
  expect(seen.map((s) => s.secret)).toEqual(["s1", "s1", "s1"]);
  localStorage.setItem("ingrest.session", "s2");
  await listNodes();
  expect(seen.at(-1)!.secret).toBe("s2");
  expect(socketProtocols()).toEqual(["ingrest", "csrf.s2"]);
  signedOut();
  expect(getCsrfToken()).toBe("");
  expect(session().authenticated).toBe(false);
});

it("the sign-in names the panel UI before there is a secret", async () => {
  serve(() => ({ challenge: "c", next: "none" }));
  await login({ body: { username: "admin", password: "p" } });
  expect(seen.map((s) => [s.secret, s.ui])).toEqual([[null, "1"]]);
});

it("the secret never leaves for another origin", async () => {
  serve(() => ({}));
  setCsrfToken("s1");
  await signedFetch("/api/openapi.json");
  await signedFetch("https://other.example/x");
  expect(seen.map((s) => s.secret)).toEqual(["s1", null]);
  expect(seen.map((s) => s.ui)).toEqual(["1", null]);
});

it("a download asks for a signed address of the chosen server and opens it", async () => {
  serve(() => ({ url: "/api/v1/signed" }));
  const clicked: string[] = [];
  vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
    this: HTMLAnchorElement,
  ) {
    clicked.push(new URL(this.href).pathname);
  });
  setCurrentNode("n1");
  await startDownload("/api/v1/files/download?path=/srv/it's a.txt");
  expect(JSON.parse(seen[0]!.body)).toEqual({
    path: "/api/v1/files/download?path=/srv/it%27s%20a.txt&node=n1",
  });
  expect(clicked).toEqual(["/api/v1/signed"]);
});
