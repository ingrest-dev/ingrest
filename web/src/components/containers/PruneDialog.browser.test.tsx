import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { render } from "../../../test/render";
import PruneDialog from "./PruneDialog";

const job = {
  id: "j1",
  kind: "containers.prune",
  target: "prune",
  status: "succeeded",
  progress: 100,
  created_at: "2026-12-01T10:00:00Z",
  started_at: "2026-12-01T10:00:00Z",
  finished_at: "2026-12-01T10:00:01Z",
  actor: "admin",
  result: { removed: 1, freed: 2048, errors: [] },
};

const posted: string[] = [];

function reply(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

beforeEach(() => {
  posted.length = 0;
  vi.stubGlobal("fetch", async (input: Request | string) => {
    const req = typeof input === "string" ? new Request(new URL(input, location.href)) : input;
    const path = new URL(req.url).pathname;
    if (path.endsWith("/prune") && req.method === "POST") {
      posted.push(await req.text());
      return reply({ job_id: "j1", status: "queued" }, 202);
    }
    if (path.endsWith("/prune")) {
      return reply({
        categories: [
          {
            key: "images",
            count: 1,
            size: 2048,
            young: 0,
            protected: 0,
            items: [{ runtime: "docker", id: "sha256:1", name: "old:1", size: 2048 }],
          },
        ],
        warnings: [],
      });
    }
    if (path.endsWith("/jobs/j1/logs")) return reply({ items: [] });
    if (path.endsWith("/jobs/j1")) return reply(job);
    if (path.endsWith("/containers/settings"))
      return reply({ prune: { auto: false, categories: [], min_age_hours: 0 } });
    return reply({});
  });
});
afterEach(() => vi.unstubAllGlobals());

it("runs the prune as a job and closes when it finished without errors", async () => {
  const onOpenChange = vi.fn();
  await using screen = await render(<PruneDialog open onOpenChange={onOpenChange} />);
  await expect.element(screen.getByText("old:1")).toBeVisible();
  await screen.getByRole("button", { name: "Clean up", exact: true }).click();
  await expect.poll(() => posted).toEqual(['{"categories":["images"]}']);
  await expect.poll(() => onOpenChange.mock.calls).toContainEqual([false]);
});
