import { afterEach, expect, test, vi } from "vite-plus/test";
import { client } from "@/api/gen/client.gen";
import "@/api/http";
import { directives } from "@/components/nginxassist";
import { LOCAL_NODE, NODE_HEADER, setCurrentNode } from "@/composables/node";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

client.setConfig({ baseUrl: "http://panel.test/api/v1" });

afterEach(() => {
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
});

test("the directive list is loaded again after each switch of the server", async () => {
  const asked: { node: string; answer: () => void }[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn((req: Request) => {
      if (req.url.endsWith("/nodes")) return Promise.resolve(Response.json({ items: [] }));
      const node = req.headers.get(NODE_HEADER) ?? LOCAL_NODE;
      return new Promise<Response>((resolve) => {
        asked.push({ node, answer: () => resolve(Response.json({ items: [{ name: node }] })) });
      });
    }),
  );
  const names = async () => (await directives()).map((d) => d.name);
  void directives();
  await vi.waitFor(() => expect(asked).toHaveLength(1));
  for (const node of ["n1", LOCAL_NODE, "n1"]) {
    const before = asked.length;
    setCurrentNode(node);
    const got = names();
    await vi.waitFor(() => expect(asked).toHaveLength(before + 1));
    asked[0]!.answer();
    asked[before]!.answer();
    expect(await got).toEqual([node]);
    expect(await names()).toEqual([node]);
    expect(asked).toHaveLength(before + 1);
  }
});
