import { useState } from "react";
import { afterEach, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import type { FileEntry } from "@/api/gen";
import { LOCAL_NODE, NODE_HEADER, setCurrentNode } from "@/composables/node";
import { render } from "../../../test/render";
import PermDialog from "./PermDialog";

function Host({ entry }: { entry: FileEntry }) {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button onClick={() => setOpen(true)}>open</button>
      <PermDialog open={open} onOpenChange={setOpen} entries={[entry]} />
    </>
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  setCurrentNode(LOCAL_NODE);
});

it("sends every step to the server the dialog was opened on", async () => {
  const seen: string[] = [];
  vi.stubGlobal("fetch", async (req: Request) => {
    const path = new URL(req.url).pathname;
    if (req.method === "GET") return Response.json({ items: [] });
    seen.push(`${req.headers.get(NODE_HEADER)} ${path}`);
    setCurrentNode(LOCAL_NODE);
    return new Response(null, { status: 204 });
  });
  setCurrentNode("n1");
  const entry = {
    name: "uploads",
    path: "/srv/site/uploads",
    type: "dir",
    perm: "0755",
    owner: "web",
    group: "web",
  } as FileEntry;
  await using screen = await render(<Host entry={entry} />);
  await userEvent.click(screen.getByRole("button", { name: "open" }));
  await expect.element(screen.getByText("/srv/site/uploads")).toBeVisible();
  await userEvent.click(screen.getByRole("checkbox").last());
  await userEvent.click(screen.getByRole("button", { name: "Save" }));
  await vi.waitFor(() =>
    expect(seen).toEqual(["n1 /api/v1/files/chmod", "n1 /api/v1/files/chown"]),
  );
});
