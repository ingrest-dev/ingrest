import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { act } from "../../test/render";
import { client as api } from "@/api/gen/client.gen";
import { LOCAL_NODE, setCurrentNode } from "@/composables/node";
import { reconnectRealtime, startRealtime, stopRealtime, useLiveInvalidate } from "./realtime";

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket | null = null;
  readyState = 0;
  subs = new Map<string, string>();
  onopen: (() => void) | null = null;
  onmessage: ((e: { data: string }) => void) | null = null;
  onclose: ((e: { code: number }) => void) | null = null;
  constructor() {
    FakeSocket.last = this;
  }
  send(raw: string) {
    const msg = JSON.parse(raw) as { op: string; id?: string; topic?: string };
    if (msg.op === "sub") this.subs.set(msg.topic!, msg.id!);
  }
  close() {}
  open() {
    this.readyState = 1;
    this.onopen?.();
  }
  emit(topic: string, type: string, data: unknown) {
    this.onmessage?.({ data: JSON.stringify({ id: this.subs.get(topic), type, data }) });
  }
}

let fetches = 0;

function Probe() {
  useLiveInvalidate();
  useQuery({
    queryKey: ["jobs", "recent"],
    queryFn: () => {
      fetches++;
      return [];
    },
  });
  return null;
}

const wait = (ms: number) => new Promise((r) => setTimeout(r, ms));

beforeEach(() => {
  fetches = 0;
  vi.stubGlobal("WebSocket", FakeSocket);
});
afterEach(() => {
  stopRealtime();
  vi.unstubAllGlobals();
});

describe("useLiveInvalidate", () => {
  it("refetches the job list at most once a second while a job reports progress", async () => {
    const client = new QueryClient();
    const container = document.createElement("div");
    const root = createRoot(container);
    startRealtime();
    await act(() =>
      root.render(
        <QueryClientProvider client={client}>
          <Probe />
        </QueryClientProvider>,
      ),
    );
    FakeSocket.last!.open();
    await vi.waitFor(() => expect(FakeSocket.last!.subs.has("jobs")).toBe(true));
    await vi.waitFor(() => expect(fetches).toBe(1));

    const job = { id: "j1", kind: "files.extract", status: "running", progress: 0 };
    for (let pct = 1; pct <= 50; pct++) {
      FakeSocket.last!.emit("jobs", "status", { ...job, progress: pct });
      await wait(10);
    }
    await wait(1100);
    expect(fetches).toBeLessThanOrEqual(3);

    const before = fetches;
    FakeSocket.last!.emit("jobs", "status", { ...job, status: "succeeded", progress: 100 });
    await vi.waitFor(() => expect(fetches).toBe(before + 1), { timeout: 300 });
    await act(() => root.unmount());
  });

  it("refetches everything after a lost connection, not after a node switch", async () => {
    const client = new QueryClient();
    const root = createRoot(document.createElement("div"));
    startRealtime();
    await act(() =>
      root.render(
        <QueryClientProvider client={client}>
          <Probe />
        </QueryClientProvider>,
      ),
    );
    FakeSocket.last!.open();
    await vi.waitFor(() => expect(fetches).toBe(1));

    reconnectRealtime();
    FakeSocket.last!.open();
    await wait(100);
    expect(fetches).toBe(1);

    const lost = FakeSocket.last!;
    lost.onclose?.({ code: 1006 });
    await vi.waitFor(() => expect(FakeSocket.last).not.toBe(lost), { timeout: 2000 });
    FakeSocket.last!.open();
    await vi.waitFor(() => expect(fetches).toBe(2));
    await act(() => root.unmount());
  });

  it("refetches data loaded well before the first connection, not data loaded just before it", async () => {
    const client = new QueryClient();
    const root = createRoot(document.createElement("div"));
    startRealtime();
    await act(() =>
      root.render(
        <QueryClientProvider client={client}>
          <Probe />
        </QueryClientProvider>,
      ),
    );
    await vi.waitFor(() => expect(fetches).toBe(1));
    await wait(1200);
    FakeSocket.last!.open();
    await vi.waitFor(() => expect(fetches).toBe(2));
    await wait(100);
    expect(fetches).toBe(2);

    reconnectRealtime();
    await wait(1200);
    FakeSocket.last!.open();
    await wait(100);
    expect(fetches).toBe(2);

    stopRealtime();
    startRealtime();
    FakeSocket.last!.open();
    await vi.waitFor(() => expect(fetches).toBe(3));
    await act(() => root.unmount());
  });

  it.each([false, true])(
    "refetches once after an own change, again when a fetch began before it (clock tick shared: %s)",
    async (sameTick) => {
      let sites = 0;
      function Sites() {
        useLiveInvalidate();
        useQuery({
          queryKey: ["sites"],
          queryFn: async () => {
            sites++;
            await wait(50);
            return [];
          },
        });
        return null;
      }
      vi.stubGlobal(
        "fetch",
        vi.fn(async () => Response.json({})),
      );
      const client = new QueryClient();
      const root = createRoot(document.createElement("div"));
      startRealtime();
      await act(() =>
        root.render(
          <QueryClientProvider client={client}>
            <Sites />
          </QueryClientProvider>,
        ),
      );
      FakeSocket.last!.open();
      await vi.waitFor(() => expect(FakeSocket.last!.subs.has("changes")).toBe(true));
      await vi.waitFor(() => expect(sites).toBe(1));
      await vi.waitFor(() => expect(client.getQueryState(["sites"])?.fetchStatus).toBe("idle"));
      const change = { op: "updateSite", tag: "Sites", target: "s1", scope: "sites:write" };

      await api.post({ url: "/sites/s1" });
      void client.invalidateQueries({ queryKey: ["sites"] });
      FakeSocket.last!.emit("changes", "change", change);
      await vi.waitFor(() => expect(sites).toBe(2));
      await wait(150);
      expect(sites).toBe(2);

      if (sameTick) vi.spyOn(performance, "now").mockReturnValue(performance.now());
      void client.refetchQueries({ queryKey: ["sites"] });
      await api.post({ url: "/sites/s1" });
      FakeSocket.last!.emit("changes", "change", change);
      vi.restoreAllMocks();
      await vi.waitFor(() => expect(sites).toBe(4));
      await wait(150);
      expect(sites).toBe(4);

      FakeSocket.last!.emit("changes", "change", change);
      await vi.waitFor(() => expect(sites).toBe(5));
      await wait(150);
      expect(sites).toBe(5);
      await act(() => root.unmount());
    },
  );
});

describe("unauthorized close", () => {
  afterEach(() => setCurrentNode(LOCAL_NODE));

  it("signs out only when this server closes the socket, a node's 4401 switches back to this server", () => {
    const seen: string[] = [];
    const on = (e: Event) => seen.push(e.type);
    window.addEventListener("ingrest:session-ended", on);
    window.addEventListener("ingrest:node-refused", on);
    const steps: [string, string, string][] = [
      ["node closes with 4401", "n1", "ingrest:node-refused"],
      ["the same node again after a new connection", "n1", "ingrest:node-refused"],
      ["this server closes with 4401", LOCAL_NODE, "ingrest:session-ended"],
      ["another node", "n2", "ingrest:node-refused"],
    ];
    for (const [name, node, want] of steps) {
      setCurrentNode(node);
      stopRealtime();
      startRealtime();
      const sock = FakeSocket.last!;
      sock.open();
      sock.onclose?.({ code: 4401 });
      expect(seen.at(-1), name).toBe(want);
    }
    expect(seen).toHaveLength(steps.length);
    window.removeEventListener("ingrest:session-ended", on);
    window.removeEventListener("ingrest:node-refused", on);
  });
});
