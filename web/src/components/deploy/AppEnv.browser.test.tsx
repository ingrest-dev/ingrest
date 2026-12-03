import { useState } from "react";
import { beforeEach, describe, expect, it, vi } from "vite-plus/test";
import type { App } from "@/api/gen";
import { render } from "../../../test/render";
import AppEnv from "./AppEnv";
import { envRows, type EnvRow } from "./app";

let sent: EnvRow[][] = [];

function app(previews: boolean): App {
  return {
    id: "01960000-0000-7000-8000-000000000001",
    name: "shop",
    spec: {
      source: { url: "https://github.com/acme/shop", trigger: "branch", branch: "main" },
      build: { builder: "dockerfile" },
      run: { port: 3000 },
      preview: previews ? { enabled: true, domain: "p.example.com" } : undefined,
    },
    env: [{ key: "PLAIN", value: "1", scope: "runtime", secret: false, preview: true }],
  } as unknown as App;
}

function Env({ a }: { a: App }) {
  const [rows, setRows] = useState(() => envRows(a.env));
  return (
    <AppEnv
      app={a}
      rows={rows}
      previews={!!a.spec.preview?.enabled}
      onChange={(next) => {
        sent.push(next);
        setRows(next);
      }}
    />
  );
}

beforeEach(() => {
  sent = [];
});

describe("app environment", () => {
  it("hides the preview switch when previews are off", async () => {
    await using screen = await render(<Env a={app(false)} />);
    await screen.getByRole("button", { name: "Variable" }).click();
    await expect.element(screen.getByLabelText("Name")).toBeVisible();
    expect(document.body.textContent).not.toContain("Pass to pull request previews");
    expect(document.body.textContent).not.toContain("· previews");
  });

  it("follows the secret switch until changed and sends the flag", async () => {
    await using screen = await render(<Env a={app(true)} />);
    await expect.poll(() => document.body.textContent).toContain("runtime · previews");
    await screen.getByRole("button", { name: "Variable" }).click();
    const preview = screen.getByRole("switch", { name: "Pass to pull request previews" });
    const secret = screen.getByRole("switch", { name: "Secret" });
    await screen.getByLabelText("Name").fill("API_TOKEN");
    await expect.element(preview).not.toBeChecked();
    await expect.element(secret).toBeChecked();
    await secret.click();
    await expect.element(preview).toBeChecked();
    await secret.click();
    await expect.element(preview).not.toBeChecked();
    await preview.click();
    await expect.element(preview).toBeChecked();
    await screen.getByLabelText("Value").fill("t0k");
    await screen.getByRole("button", { name: "Apply" }).click();
    await expect.poll(() => sent.length).toBe(1);
    expect(sent[0]).toEqual([
      expect.objectContaining({ key: "PLAIN", preview: true }),
      expect.objectContaining({ key: "API_TOKEN", secret: true, preview: true }),
    ]);
  });
});

describe("env var sheet", () => {
  it("is a sheet; cancel drops the edit and reopening starts blank", async () => {
    await using screen = await render(<Env a={app(false)} />);
    const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');
    for (let round = 0; round < 2; round++) {
      await screen.getByRole("button", { name: "Variable" }).click();
      const el = await vi.waitFor(() => {
        expect(sheet()).not.toBeNull();
        return sheet()!;
      });
      expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
      const buttons = [...el.querySelectorAll<HTMLElement>('[data-slot="sheet-footer"] button')];
      expect(buttons.map((b) => b.textContent)).toEqual(["Cancel", "Apply"]);
      expect(buttons.map((b) => b.offsetHeight)).toEqual([32, 32]);
      const name = screen.getByLabelText("Name");
      await expect.element(name).toHaveValue("");
      await name.fill("CHANGED");
      await expect.element(name).toHaveValue("CHANGED");
      await screen.getByRole("button", { name: "Cancel" }).click();
      await vi.waitFor(() => expect(sheet()).toBeNull());
    }
    expect(sent).toEqual([]);
  });
});
