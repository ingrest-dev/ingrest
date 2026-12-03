import { QueryClient } from "@tanstack/react-query";
import { expect, test, vi } from "vite-plus/test";
import { client } from "@/api/gen/client.gen";
import { queries } from "@/queries";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

client.setConfig({ baseUrl: "http://panel.test/api/v1" });

const row = (i: number) => ({
  at: new Date(Date.UTC(2026, 10, 5, 10, 0, i)).toISOString(),
  name: `n${i}.test`,
  workload: "host",
  type: "A",
  rcode: "NOERROR",
  source: "",
});

test("raw DNS polling asks only for new rows and drops them when the log resets", async () => {
  let ring: ReturnType<typeof row>[] = [];
  const asked: (string | null)[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (req: Request) => {
      const after = new URL(req.url).searchParams.get("after");
      asked.push(after);
      const newest = [...ring].reverse();
      const reset = !!after && (!ring.length || ring[0]!.at > after);
      const items = reset || !after ? newest : newest.filter((r) => r.at > after);
      return Response.json({ items, reset });
    }),
  );
  const qc = new QueryClient();
  const poll = () => qc.fetchQuery({ ...queries.outboundQueries(""), staleTime: 0 });
  const names = async () => (await poll()).map((r) => r.name);

  ring = [row(1), row(2)];
  expect(await names()).toEqual(["n2.test", "n1.test"]);
  ring.push(row(3));
  expect(await names()).toEqual(["n3.test", "n2.test", "n1.test"]);
  expect(await names()).toEqual(["n3.test", "n2.test", "n1.test"]);
  ring = [];
  expect(await names()).toEqual([]);
  ring = [row(4)];
  expect(await names()).toEqual(["n4.test"]);
  expect(asked).toEqual([null, row(2).at, row(3).at, row(3).at, null]);
});
