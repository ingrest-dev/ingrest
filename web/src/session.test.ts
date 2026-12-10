import { afterEach, expect, test, vi } from "vite-plus/test";
import { client } from "@/api/gen/client.gen";
import { queryClient } from "@/queryClient";
import { refreshSession } from "@/session";

const stored = new Map<string, string>();

vi.hoisted(() => {
  vi.stubGlobal("localStorage", {
    getItem: (k: string) => stored.get(k) ?? null,
    setItem: (k: string, v: string) => stored.set(k, v),
    removeItem: (k: string) => stored.delete(k),
  });
});

client.setConfig({ baseUrl: "http://panel.test/api/v1" });

afterEach(() => {
  stored.clear();
  queryClient.clear();
});

function status(authenticated: boolean) {
  vi.stubGlobal(
    "fetch",
    vi.fn(async () =>
      Response.json({ authenticated, setup_required: false, passkeys_enabled: false }),
    ),
  );
}

function seed() {
  stored.set("ingrest.cache", JSON.stringify({ build: "b", entries: [] }));
  queryClient.setQueryData(["account"], { username: "admin" });
  queryClient.setQueryData(["nodes", "local"], { id: "local" });
}

test("an ended session drops the cached account and server summary", async () => {
  seed();
  status(false);
  await refreshSession();
  expect(stored.has("ingrest.cache")).toBe(false);
  expect(queryClient.getQueryData(["account"])).toBeUndefined();
  expect(queryClient.getQueryData(["nodes", "local"])).toBeUndefined();
});

test("a live session keeps them", async () => {
  seed();
  status(true);
  await refreshSession();
  expect(stored.has("ingrest.cache")).toBe(true);
  expect(queryClient.getQueryData(["account"])).toEqual({ username: "admin" });
});
