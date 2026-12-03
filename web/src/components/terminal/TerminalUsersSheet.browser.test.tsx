import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { page, userEvent, type Locator } from "vite-plus/test/browser";
import { useState } from "react";
import type { TermUser } from "@/api/gen";
import { render } from "../../../test/render";
import TerminalUsersSheet, { createBody, formReady } from "./TerminalUsersSheet";

const PRIVATE =
  "-----BEGIN OPENSSH PRIVATE KEY-----\nb3BlbnNzaC1rZXktdjEA\n-----END OPENSSH PRIVATE KEY-----\n";

function user(name: string, extra: Partial<TermUser> = {}): TermUser {
  return {
    id: `0190000${name.length}-0000-7000-8000-00000000000${name.length}`,
    name,
    uid: 1001,
    home: `/home/${name}`,
    shell: "/bin/bash",
    sudo: true,
    password: true,
    keys: 0,
    created: true,
    state: "ok",
    created_at: "2026-11-11T10:00:00Z",
    ...extra,
  };
}

let listed: TermUser[] = [];
let sent: { path: string; method: string; body: unknown }[] = [];
let reply: (path: string, body: Record<string, unknown>) => Response | undefined = () => undefined;

function respond(body: unknown, status = 200) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": status >= 400 ? "application/problem+json" : "application/json" },
  });
}

beforeEach(() => {
  listed = [];
  sent = [];
  reply = () => undefined;
  vi.stubGlobal("fetch", async (input: Request) => {
    const path = new URL(input.url).pathname.replace(/^\/api\/v1/, "");
    if (input.method === "GET") {
      if (path === "/terminal/users") return respond({ items: listed });
      if (path === "/terminal/users/candidates")
        return respond({
          items: [
            {
              name: "carol",
              uid: 1002,
              home: "/home/carol",
              shell: "/bin/sh",
              sudo: false,
              password: true,
              keys: 1,
            },
          ],
        });
      return respond({ items: [] });
    }
    const body = input.method === "DELETE" ? {} : await input.json();
    sent.push({ path, method: input.method, body });
    const custom = reply(path, body);
    if (custom) return custom;
    if (path === "/terminal/users/connect") {
      const u = user(body.name, { created: false });
      listed.push(u);
      return respond(u, 201);
    }
    if (path === "/terminal/users") {
      const u = user(body.name, { sudo: body.sudo, keys: body.login === "key" ? 1 : 0 });
      listed.push(u);
      return respond(
        { user: u, private_key: body.login === "key" && !body.key ? PRIVATE : undefined },
        201,
      );
    }
    if (input.method === "DELETE") {
      listed = listed.filter((u) => !path.endsWith(u.id));
      return new Response(null, { status: 204 });
    }
    return respond({});
  });
});
afterEach(() => {
  vi.unstubAllGlobals();
});

function Harness({ onShell }: { onShell?: (u: TermUser) => void }) {
  const [open, setOpen] = useState(true);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        reopen
      </button>
      <TerminalUsersSheet
        open={open}
        onOpenChange={setOpen}
        shells={["/bin/bash", "/bin/sh"]}
        defaultShell="/bin/bash"
        panelUser="root"
        onOpenShell={onShell}
      />
    </>
  );
}

async function click(l: Locator) {
  await expect.element(l).toBeVisible();
  await l.click();
}

function lastBody() {
  return sent.at(-1)?.body as Record<string, unknown>;
}

describe("terminal users sheet", () => {
  it("walks create, key once, connect and disconnect", async () => {
    await page.viewport(1440, 900);
    await using screen = await render(<Harness />);
    await expect
      .element(screen.getByText("No terminal users yet. The terminal runs as root."))
      .toBeVisible();

    await click(screen.getByRole("button", { name: "Add user" }));
    const create = screen.getByRole("button", { name: "Create" });
    await expect.element(create).toBeDisabled();
    await userEvent.fill(screen.getByLabelText("User name"), "Ann");
    await expect.element(screen.getByLabelText("User name")).toHaveValue("ann");
    await userEvent.fill(screen.getByLabelText("Password", { exact: true }), "short");
    await expect.element(create).toBeDisabled();
    await userEvent.fill(
      screen.getByLabelText("Password", { exact: true }),
      "correct-horse-battery",
    );
    await click(create);
    await expect.poll(lastBody).toEqual({
      name: "ann",
      login: "password",
      password: "correct-horse-battery",
      shell: "/bin/bash",
      sudo: true,
    });
    await expect.element(screen.getByText("ann", { exact: true })).toBeVisible();

    await click(screen.getByRole("button", { name: "Add user" }));
    await expect.element(screen.getByLabelText("User name")).toHaveValue("");
    await click(screen.getByRole("radio", { name: /New, SSH key/ }));
    await userEvent.fill(screen.getByLabelText("User name"), "bob");
    await click(screen.getByRole("switch", { name: /sudo rights/ }));
    await expect.element(screen.getByLabelText("Password (optional)")).toBeVisible();
    await click(screen.getByRole("button", { name: "Create" }));
    await expect
      .poll(lastBody)
      .toEqual({ name: "bob", login: "key", shell: "/bin/bash", sudo: false });
    await expect.element(screen.getByText("Save the private key")).toBeVisible();
    expect(document.querySelector("[data-slot=sheet-body] code")?.textContent).toBe(PRIVATE);
    await click(screen.getByRole("button", { name: "Done" }));
    expect(document.body.textContent).not.toContain("BEGIN OPENSSH");

    await click(screen.getByRole("button", { name: "Add user" }));
    await click(screen.getByRole("radio", { name: /Existing user/ }));
    await expect.element(screen.getByRole("button", { name: "Connect" })).toBeDisabled();
    await click(screen.getByRole("combobox", { name: "User" }));
    await click(screen.getByRole("option", { name: /carol/ }));
    await expect.element(screen.getByText("/home/carol · /bin/sh")).toBeVisible();
    await click(screen.getByRole("button", { name: "Connect" }));
    await expect.poll(lastBody).toEqual({ name: "carol", sudo: true });

    await click(screen.getByRole("button", { name: "Disconnect carol" }));
    await click(screen.getByRole("alertdialog").getByRole("button", { name: "Disconnect" }));
    await expect.poll(() => listed.map((u) => u.name)).toEqual(["ann", "bob"]);
    expect(sent.at(-1)?.method).toBe("DELETE");
  });

  it("shows the generated key once, also after closing the sheet", async () => {
    await page.viewport(400, 860);
    await using screen = await render(<Harness />);
    await click(screen.getByRole("button", { name: "Add user" }));
    await click(screen.getByRole("radio", { name: /New, SSH key/ }));
    await userEvent.fill(screen.getByLabelText("User name"), "kim");
    await userEvent.fill(
      screen.getByLabelText("Password", { exact: true }),
      "correct-horse-battery",
    );
    await click(screen.getByRole("button", { name: "Create" }));
    await expect.element(screen.getByText("Save the private key")).toBeVisible();
    await userEvent.keyboard("{Escape}");
    await expect.element(screen.getByRole("dialog")).not.toBeInTheDocument();
    await click(screen.getByRole("button", { name: "reopen" }));
    await expect.element(screen.getByText("kim", { exact: true })).toBeVisible();
    expect(document.body.textContent).not.toContain("BEGIN OPENSSH");
  });

  it("puts server errors on their fields and clears them on a mode change", async () => {
    reply = (path) =>
      path === "/terminal/users"
        ? respond(
            {
              status: 422,
              code: "invalid_terminal_user",
              detail: "home: already exists",
              errors: [{ location: "body.home", message: "already exists" }],
            },
            422,
          )
        : undefined;
    await using screen = await render(<Harness />);
    await click(screen.getByRole("button", { name: "Add user" }));
    await userEvent.fill(screen.getByLabelText("User name"), "ann");
    await userEvent.fill(
      screen.getByLabelText("Password", { exact: true }),
      "correct-horse-battery",
    );
    await click(screen.getByRole("button", { name: "Create" }));
    await expect.element(screen.getByText("already exists")).toBeVisible();
    await click(screen.getByRole("radio", { name: /New, SSH key/ }));
    await expect.element(screen.getByText("already exists")).not.toBeInTheDocument();
    await click(screen.getByRole("radio", { name: /New, password/ }));
    await expect.element(screen.getByLabelText("User name")).toHaveValue("ann");
  });

  it("opens a shell only for users in a good state", async () => {
    listed = [user("ann"), user("gone", { state: "missing", home: "", shell: "/bin/bash" })];
    const shells: string[] = [];
    await using screen = await render(<Harness onShell={(u) => shells.push(u.name)} />);
    await expect.element(screen.getByText("Removed from the host")).toBeVisible();
    const rows = [...document.querySelectorAll("[data-slot=terminal-users] > div")].map(
      (r) => r.textContent ?? "",
    );
    expect(rows[1]).toContain("uid 1001");
    expect(rows[1]).not.toContain("no password");
    await expect
      .element(screen.getByRole("button", { name: "Open a shell as gone" }))
      .toBeDisabled();
    await click(screen.getByRole("button", { name: "Open a shell as ann" }));
    expect(shells).toEqual(["ann"]);
  });
});

describe("root shell switch", () => {
  it("turns the root shell on through the settings", async () => {
    await using screen = await render(<Harness />);
    const sw = screen.getByRole("switch", { name: /Root shell as root/ });
    await expect.element(sw).not.toBeChecked();
    await click(sw);
    await expect
      .poll(() => sent.find((x) => x.path === "/terminal/settings"))
      .toEqual({ path: "/terminal/settings", method: "PUT", body: { root_shell: true } });
  });
});

describe("terminal user form", () => {
  const base = {
    mode: "password" as const,
    name: " ann ",
    shell: "/bin/bash",
    home: "",
    password: "correct-horse-battery",
    keySource: "generate" as const,
    key: "",
    sudo: true,
    existing: "",
  };
  it("needs a password for password login and for sudo", () => {
    expect(formReady(base)).toBe(true);
    expect(formReady({ ...base, password: "" })).toBe(false);
    expect(formReady({ ...base, mode: "key", password: "" })).toBe(false);
    expect(formReady({ ...base, mode: "key", password: "", sudo: false })).toBe(true);
    expect(formReady({ ...base, mode: "key", keySource: "paste", key: " " })).toBe(false);
    expect(formReady({ ...base, mode: "existing" })).toBe(false);
    expect(formReady({ ...base, mode: "existing", existing: "carol" })).toBe(true);
  });
  it("sends a pasted key only in key mode", () => {
    expect(createBody({ ...base, key: "ssh-ed25519 AAA", keySource: "paste" }).key).toBeUndefined();
    expect(
      createBody({ ...base, mode: "key", key: " ssh-ed25519 AAA ", keySource: "paste" }),
    ).toMatchObject({
      name: "ann",
      login: "key",
      key: "ssh-ed25519 AAA",
    });
    expect(createBody({ ...base, mode: "key", key: "ssh-ed25519 AAA" }).key).toBeUndefined();
  });
});
