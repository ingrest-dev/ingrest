import { afterEach, beforeEach, expect, it, vi } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import type { Site } from "@/api/gen";
import { render } from "../../../test/render";
import SiteEditPage from "@/pages/SiteEditPage";

const ID = "01960000-0000-7000-8000-0000000000f1";
const DIR = "/srv/sites/web";

const site = {
  id: ID,
  node_id: "local",
  name: "web",
  type: "static",
  enabled: true,
  dir: DIR,
  spec: { domains: ["web.test"], static: {} },
  created_at: "2026-11-01T00:00:00Z",
  updated_at: "2026-11-01T00:00:00Z",
} as unknown as Site;

const entry = (name: string, type: "dir" | "file") => ({
  name,
  path: name === "web" ? DIR : `${DIR}/${name}`,
  type,
  size: 0,
  mode: type === "dir" ? "drwxr-xr-x" : "-rw-r--r--",
  perm: type === "dir" ? "0755" : "0644",
  owner: "root",
  group: "root",
  uid: 0,
  gid: 0,
  mtime: "2026-11-01T00:00:00Z",
});

let writes: { path: string; body: Record<string, unknown> }[] = [];
let puts: Site["spec"][] = [];
let kernel: Record<string, unknown> | null = null;

beforeEach(() => {
  writes = [];
  puts = [];
  kernel = null;
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    const path = url.pathname.replace(/^\/api\/v1/, "");
    if (input.method === "PUT" && path === `/sites/${ID}`) {
      const body = (await input.json()) as Site;
      puts.push(body.spec);
      const bad = (body.spec.read ?? []).findIndex((p) => p.startsWith("..") || !p);
      if (bad >= 0)
        return Response.json(
          {
            status: 422,
            title: "Unprocessable Entity",
            errors: [
              {
                location: `body.spec.read[${bad}]`,
                message: "must be a clean relative path inside the site directory",
              },
            ],
          },
          { status: 422 },
        );
      return Response.json({ dry_run: true, changed: true, diff: "+x", site: body });
    }
    if (path === "/webserver/kernel")
      return kernel ? Response.json(kernel) : Response.json({}, { status: 403 });
    if (path === "/webserver/kernel/denials")
      return Response.json({
        items: [
          {
            path: `${DIR}/data/secret.txt`,
            site: "web",
            operation: "open",
            mask: "r",
            profile: "ingrest-edge-worker",
            command: "nginx",
            count: 2,
            first: "2026-12-01T10:00:00Z",
            last: "2026-12-01T10:05:00Z",
          },
        ],
      });
    if (input.method === "POST" && (path === "/files/chown" || path === "/files/chmod")) {
      writes.push({ path, body: (await input.json()) as Record<string, unknown> });
      return new Response(null, { status: 204 });
    }
    if (path === `/sites/${ID}`) return Response.json(site);
    if (path === "/sites") return Response.json({ items: [site] });
    if (path === "/certificates") return Response.json({ items: [] });
    if (path === `/sites/${ID}/files/access`)
      return Response.json({ worker: { uid: 101, gid: 101, user: "ingrest-edge" } });
    if (path === "/files/stat") return Response.json(entry("web", "dir"));
    if (path === "/files")
      return Response.json({
        path: DIR,
        zone: "free",
        entries: [
          entry("uploads", "dir"),
          entry(".env.d", "dir"),
          entry(".env", "file"),
          entry("index.html", "file"),
        ],
      });
    if (path === "/files/owners")
      return Response.json({
        users: [{ name: "root", id: 0, system: false }],
        groups: [
          { name: "root", id: 0, system: false },
          { name: "ingrest-edge", id: 101, system: true },
        ],
      });
    if (path.endsWith("/config"))
      return Response.json({
        applied: true,
        content: "",
        drift: [],
        extra: [],
        path: "http.d/web.conf",
        routes: [],
      });
    return Response.json({}, { status: 404 });
  });
});
afterEach(() => vi.unstubAllGlobals());

it("previews and applies recursive permissions that leave .env files alone", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#files` },
  );
  const skip = String.raw`\( -name .env -o -name '.env.*' \) -prune -o`;
  const preview = () => document.querySelector('[data-code-title="sh"], pre')?.textContent ?? "";
  await expect.poll(() => preview()).toContain(`find '${DIR}' ${skip} -type f -exec chmod 0644`);
  await expect.poll(() => preview()).toContain(`chown -R`);
  await expect.element(screen.getByText("index.html")).toBeVisible();
  expect(screen.getByRole("checkbox", { name: "Writable" }).elements()).toHaveLength(1);
  await userEvent.click(screen.getByRole("checkbox", { name: "Writable" }));
  await expect
    .poll(() => preview())
    .toContain(`find '${DIR}/uploads' ${skip} -type f -exec chmod 0664`);
  for (const line of preview()
    .split("\n")
    .filter((l) => l.startsWith("find ")))
    expect(line.split(skip).length - 1).toBe(2);

  await userEvent.click(screen.getByRole("button", { name: "Apply permissions" }));
  await userEvent.click(
    screen.getByRole("alertdialog").getByRole("button", { name: "Apply permissions" }),
  );
  await expect.poll(() => writes.length).toBe(3);
  expect(writes.map((w) => w.path)).toEqual(["/files/chown", "/files/chmod", "/files/chmod"]);
  expect(writes[1]!.body).toMatchObject({
    paths: [DIR],
    mode: "0644",
    dir_mode: "0755",
    recursive: true,
  });
  expect(writes[2]!.body).toMatchObject({
    paths: [`${DIR}/uploads`],
    mode: "0664",
    dir_mode: "0775",
    recursive: true,
  });
});

it("edits the folders the web server reads as part of the draft", async () => {
  await page.viewport(1440, 900);
  kernel = { state: "active", denials: true, whole: [] };
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#files` },
  );
  const all = screen.getByRole("switch", { name: "Whole site folder" });
  const add = screen.getByRole("button", { name: "Add folder" });
  const folder = (n: number) => screen.getByRole("textbox", { name: `Folder ${n}` });
  const changes = () =>
    [...document.querySelectorAll("p,span")].find((e) => /^\d+ changes?$/.test(e.textContent ?? ""))
      ?.textContent;
  const check = async () => {
    const before = puts.length;
    await screen.getByRole("button", { name: "Check and apply" }).click();
    await expect.poll(() => puts.length).toBe(before + 1);
    const last = puts.at(-1)!;
    await page.getByRole("dialog").getByRole("button", { name: "Close" }).first().click();
    await expect.poll(() => document.querySelector("[role=dialog]")).toBeNull();
    return last;
  };
  await expect.element(screen.getByText(`${DIR}/data/secret.txt`)).toBeVisible();
  await expect.element(all).not.toBeChecked();
  expect(changes()).toBeUndefined();

  await add.click();
  await userEvent.fill(folder(1).element(), "uploads");
  await add.click();
  await userEvent.fill(folder(2).element(), "storage/app/public");
  await expect.poll(changes).toBe("1 change");
  expect((await check()).read).toEqual(["uploads", "storage/app/public"]);

  await screen.getByRole("button", { name: "Delete" }).first().click();
  await expect.element(folder(1)).toHaveValue("storage/app/public");
  await expect.element(folder(2)).not.toBeInTheDocument();
  await screen.getByRole("button", { name: "Delete" }).first().click();
  await expect.poll(changes).toBeUndefined();

  await add.click();
  await userEvent.fill(folder(1).element(), "uploads");
  await add.click();
  await userEvent.fill(folder(2).element(), "../other");
  const bad = await check();
  expect(bad.read).toEqual(["uploads", "../other"]);
  await expect
    .element(screen.getByText("must be a clean relative path inside the site directory"))
    .toBeVisible();
  await expect.element(folder(2)).toHaveAttribute("aria-invalid", "true");
  await expect.element(folder(1)).not.toHaveAttribute("aria-invalid");

  await all.click();
  await expect.element(add).not.toBeInTheDocument();
  const whole = await check();
  expect(whole.read_all).toBe(true);
  expect(whole.read).toEqual(["uploads", "../other"]);

  await all.click();
  await expect.element(folder(2)).toHaveValue("../other");
  await screen.getByRole("button", { name: "Delete" }).nth(1).click();
  const back = await check();
  expect(back.read_all).toBeUndefined();
  expect(back.read).toEqual(["uploads"]);
});

it("explains when the site already reads its whole folder", async () => {
  await page.viewport(1440, 900);
  kernel = { state: "active", denials: true, whole: ["web"] };
  await using screen = await render(
    <div className="flex h-[900px] flex-col">
      <SiteEditPage id={ID} />
    </div>,
    { path: `/sites/${ID}#files` },
  );
  await expect.element(screen.getByText(/already reads the whole site folder/)).toBeVisible();
  await screen.getByRole("switch", { name: "Whole site folder" }).click();
  await expect
    .element(screen.getByText(/already reads the whole site folder/))
    .not.toBeInTheDocument();
});
