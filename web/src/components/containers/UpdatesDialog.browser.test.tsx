import { afterEach, expect, it, vi } from "vite-plus/test";
import type { ContainerUpdateItem, UpdatesOverview } from "@/api/gen";
import { render } from "../../../test/render";
import UpdatesDialog from "./UpdatesDialog";

afterEach(() => {
  vi.unstubAllGlobals();
});

const base: ContainerUpdateItem = {
  id: "c1",
  name: "web",
  runtime: "docker",
  image: "ghcr.io/org/app:1.0.0",
  status: "current",
  when: "notify",
  follow: "digest",
  updatable: true,
};

const calls: string[] = [];
function serve(items: ContainerUpdateItem[]) {
  let current = items;
  const puts: unknown[] = [];
  const posts: unknown[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    calls.push(`${input.method} ${url.pathname}`);
    let body: unknown = {};
    let status = 200;
    if (url.pathname.endsWith("/containers/updates")) {
      body = { window: "03:00–05:00", items: current, images: [] } satisfies UpdatesOverview;
    } else if (url.pathname.endsWith("/update-policy") && input.method === "PUT") {
      const next = (await input.json()) as Pick<ContainerUpdateItem, "when" | "follow">;
      puts.push(next);
      current = current.map((i) =>
        i.follow === next.follow && i.when === next.when
          ? i
          : next.follow === "minor"
            ? { ...i, ...next, kind: "tag", status: "update", target_tag: "1.1.0" }
            : { ...i, ...next },
      );
      body = { ...current[0], ...next };
    } else if (url.pathname.endsWith("/update") && input.method === "POST") {
      posts.push(await input.json());
      body = { job_id: "job-1", status: "queued" };
      status = 202;
    }
    return new Response(JSON.stringify(body), {
      status,
      headers: { "Content-Type": "application/json" },
    });
  });
  return { puts, posts };
}

it("shows a tag move, keeps the follow policy and sends the target tag", async () => {
  const api = serve([
    {
      ...base,
      status: "update",
      kind: "tag",
      follow: "patch",
      tag: "1.0.0",
      target_tag: "1.0.1",
      newest_tag: "1.1.0",
      skipped: ["1.0.2"],
    },
  ]);
  await using screen = await render(<UpdatesDialog open />);
  await expect.element(screen.getByText("1.0.1", { exact: true })).toBeVisible();
  await expect
    .element(screen.getByText("1.1.0 is out; this policy does not take it"))
    .toBeVisible();
  await expect
    .element(screen.getByText("Skipped after a failed update: 1.0.2; newer tags are still offered"))
    .toBeVisible();
  await expect
    .poll(
      () =>
        document.querySelector("[aria-label='Versions for web'] [data-slot=select-value]")
          ?.textContent,
    )
    .toBe("Patch releases");

  await screen.getByRole("combobox", { name: "Versions for web" }).click();
  await screen.getByRole("option", { name: /^Minor releases/ }).click();
  await expect.poll(() => api.puts).toEqual([{ when: "notify", follow: "minor" }]);
  await expect.element(screen.getByText("1.1.0", { exact: true })).toBeVisible();
  expect(calls.filter((c) => c.startsWith("PUT"))).toHaveLength(1);

  await screen.getByRole("button", { name: "Update (1)" }).click();
  await expect.poll(() => api.posts).toEqual([{ snapshot: true, tag: "1.1.0" }]);
});

it("sends no tag for a digest update", async () => {
  const api = serve([
    {
      ...base,
      status: "update",
      kind: "digest",
      local_digest: "sha256:aaaaaaa1",
      remote_digest: "sha256:bbbbbbb2",
    },
  ]);
  await using screen = await render(<UpdatesDialog open />);
  await expect.element(screen.getByText("bbbbbbb")).toBeVisible();
  await screen.getByRole("button", { name: "Update (1)" }).click();
  await expect.poll(() => api.posts).toEqual([{ snapshot: true, digest: true }]);
});

it("shows what a security tag fixes and sends it", async () => {
  const api = serve([
    {
      ...base,
      status: "update",
      kind: "security",
      follow: "security",
      tag: "1.0.0",
      target_tag: "1.1.0",
      security_tag: "1.1.0",
      security_fixes: 3,
      security_checked_at: new Date().toISOString(),
    },
  ]);
  await using screen = await render(<UpdatesDialog open />);
  await expect.element(screen.getByText(/^Fixes 3 vulnerabilities · scanned/)).toBeVisible();
  await screen.getByRole("button", { name: "Update (1)" }).click();
  await expect.poll(() => api.posts).toEqual([{ snapshot: true, tag: "1.1.0" }]);
});

it("keeps the last choice while an earlier save finishes", async () => {
  let current: ContainerUpdateItem[] = [
    { ...base, status: "update", kind: "digest", remote_digest: "sha256:bbbbbbb2" },
  ];
  const release: (() => void)[] = [];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (url.pathname.endsWith("/update-policy") && input.method === "PUT") {
      const next = (await input.json()) as Pick<ContainerUpdateItem, "when" | "follow">;
      await new Promise<void>((resolve) => release.push(resolve));
      current = current.map((i) => ({ ...i, ...next }));
      return Response.json({ ...current[0] });
    }
    return Response.json({ window: "03:00–05:00", items: current, images: [] });
  });
  await using screen = await render(<UpdatesDialog open />);
  const shown = () =>
    document.querySelector("[aria-label='Versions for web'] [data-slot=select-value]")?.textContent;
  await expect.poll(shown).toBe("Same tag only");

  await screen.getByRole("combobox", { name: "Versions for web" }).click();
  await screen.getByRole("option", { name: /^Patch releases/ }).click();
  await expect.poll(() => release.length).toBe(1);
  await screen.getByRole("combobox", { name: "Versions for web" }).click();
  await screen.getByRole("option", { name: /^Minor releases/ }).click();
  await expect.poll(() => release.length).toBe(2);
  expect(shown()).toBe("Minor releases");

  release[0]();
  await expect.poll(() => current[0].follow).toBe("patch");
  await new Promise((r) => setTimeout(r, 100));
  expect(shown()).toBe("Minor releases");
  release[1]();
  await expect.poll(() => current[0].follow).toBe("minor");
  await expect.poll(shown).toBe("Minor releases");
});

it("explains why tags are not followed and a held digest", async () => {
  serve([
    {
      ...base,
      status: "update",
      kind: "digest",
      remote_digest: "sha256:ccccccc3",
      follow: "minor",
      tag: "latest",
      tag_note: "not_version",
    },
    {
      ...base,
      id: "c2",
      name: "api",
      status: "update",
      kind: "digest",
      follow: "digest",
      when: "window",
      remote_digest: "sha256:bbbbbbb2",
      skipped: ["1.0.0@bbbbbbb2cccc"],
    },
    {
      ...base,
      id: "c3",
      name: "shop-web-1",
      status: "update",
      kind: "digest",
      follow: "patch",
      remote_digest: "sha256:ddddddd4",
      stack: "shop",
      service: "web",
      tag: "1.0.0",
      tag_note: "unapplied",
    },
  ]);
  await using screen = await render(<UpdatesDialog open />);
  await expect
    .element(
      screen.getByText(
        "The tag latest is not a version like 1.2 or 1.2.3, so newer tags are not followed",
      ),
    )
    .toBeVisible();
  await expect
    .element(
      screen.getByText("The window skips the new digest after it failed; update by hand to retry"),
    )
    .toBeVisible();
  await expect
    .element(
      screen.getByText("The stack has changes that are not applied; apply it to get newer tags"),
    )
    .toBeVisible();
  expect(document.body.textContent).not.toContain("1.0.0@bbbbbbb2cccc");
});

it("updates a stack service once for all its replicas", async () => {
  const replica = {
    ...base,
    status: "update" as const,
    kind: "digest" as const,
    remote_digest: "sha256:bbbbbbb2",
    stack: "shop",
    service: "web",
  };
  const api = serve([
    { ...replica, id: "r1", name: "shop-web-1" },
    { ...replica, id: "r2", name: "shop-web-2" },
    {
      ...base,
      id: "c3",
      name: "db",
      status: "update",
      kind: "tag",
      tag: "1.0.0",
      target_tag: "1.0.1",
    },
  ]);
  await using screen = await render(<UpdatesDialog open />);
  await screen.getByRole("button", { name: "Update (3)" }).click();
  await expect.poll(() => api.posts.length).toBe(2);
  await new Promise((r) => setTimeout(r, 100));
  expect(api.posts).toEqual([
    { snapshot: true, digest: true },
    { snapshot: true, tag: "1.0.1" },
  ]);
});

it("lists containers the update check could not read", async () => {
  vi.stubGlobal("fetch", async () => {
    const body = {
      window: "03:00–05:00",
      items: [],
      images: [],
      warnings: ["docker: container 0123456789ab: daemon busy"],
    } satisfies UpdatesOverview;
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  });
  await using screen = await render(<UpdatesDialog open />);
  await expect
    .element(screen.getByText("docker: container 0123456789ab: daemon busy"))
    .toBeVisible();
  await expect.element(screen.getByText(/could not be read/)).toBeVisible();
});
