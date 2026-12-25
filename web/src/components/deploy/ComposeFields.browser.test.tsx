import { useEffect } from "react";
import { useImmer } from "use-immer";
import { describe, expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import type { AppDetectOutBody } from "@/api/gen";
import { render } from "../../../test/render";
import { ComposeBuildFields } from "./ComposeFields";
import { blankAppForm, type AppForm } from "./appForm";

const pocket: AppDetectOutBody = {
  ok: true,
  ref: "main",
  items: [],
  lfs: false,
  compose: ["compose.yml"],
  compose_files: [
    {
      file: "compose.yml",
      profiles: ["dev", "ssr", "static"],
      services: [
        { name: "builder", image: "oven/bun:1", build: false, profiles: ["static"], ports: [] },
        { name: "pocketbase", image: "pocketbase", build: false, profiles: [], ports: [8090] },
      ],
    },
  ],
};

function Harness({
  detection,
  onForm,
}: {
  detection?: AppDetectOutBody;
  onForm: (f: AppForm) => void;
}) {
  const [f, updateF] = useImmer<AppForm>(() => ({
    ...blankAppForm(),
    builder: "compose",
    compose: "compose.yml",
  }));
  useEffect(() => {
    onForm(f);
  }, [f, onForm]);
  return <ComposeBuildFields f={f} updateF={updateF} detection={detection} err={() => undefined} />;
}

describe("compose profiles", () => {
  it("typed profiles keep the text field until the user is done", async () => {
    const out: { f?: AppForm } = {};
    await using screen = await render(<Harness onForm={(f) => void (out.f = f)} />);
    const input = screen.getByRole("textbox", { name: "Profiles" });
    await userEvent.click(input);
    const steps: [string, string[]][] = [
      ["s", ["s"]],
      ["tatic", ["static"]],
      [",", ["static"]],
      [" ", ["static"]],
      ["ssr", ["static", "ssr"]],
      [" static", ["static", "ssr"]],
    ];
    let typed = "";
    for (const [keys, want] of steps) {
      await userEvent.keyboard(keys);
      typed += keys;
      expect(screen.getByRole("textbox", { name: "Profiles" }).element()).toBe(input.element());
      expect((input.element() as HTMLInputElement).value).toBe(typed);
      expect(out.f?.profiles).toEqual(want);
    }
    await userEvent.clear(input);
    expect(out.f?.profiles).toEqual([]);
  });

  it("detected profiles toggle and warn while none is chosen", async () => {
    const out: { f?: AppForm } = {};
    await using screen = await render(
      <Harness detection={pocket} onForm={(f) => void (out.f = f)} />,
    );
    const warning = () => screen.container.querySelector('[data-slot="alert"]');
    expect(warning()?.textContent).toContain("pocketbase");
    const chip = screen.getByRole("button", { name: "static" });
    for (const [on, want] of [
      [true, ["static"]],
      [false, []],
      [true, ["static"]],
    ] as const) {
      await userEvent.click(chip);
      expect(out.f?.profiles).toEqual(want);
      expect(chip.element().getAttribute("aria-pressed")).toBe(String(on));
      expect(!!warning()).toBe(!on);
    }
  });
});

describe("external volumes and networks", () => {
  it("adds and removes names, and hides the lists under host access", async () => {
    const out: { f?: AppForm } = {};
    await using screen = await render(<Harness onForm={(f) => void (out.f = f)} />);
    const volumes = screen.getByRole("textbox", { name: "External volumes" });
    const networks = screen.getByRole("textbox", { name: "External networks" });
    await userEvent.click(volumes);
    await userEvent.keyboard("pgdata{Enter}media{Enter}");
    expect(out.f?.extVolumes).toEqual(["pgdata", "media"]);
    await userEvent.click(networks);
    await userEvent.keyboard("proxy");
    await userEvent.click(volumes);
    expect(out.f?.extNetworks).toEqual(["proxy"]);
    await userEvent.keyboard("{Backspace}{Backspace}");
    expect(out.f?.extVolumes).toEqual(["pgdata"]);

    const host = screen.getByRole("checkbox", { name: /Host access/ });
    await userEvent.click(host);
    expect(screen.container.querySelector("#app-ext-volumes")).toBeNull();
    expect(out.f?.extVolumes).toEqual(["pgdata"]);
    await userEvent.click(host);
    await expect.poll(() => screen.container.querySelector("#app-ext-volumes")).not.toBeNull();
    expect(screen.container.textContent).toContain("pgdata");
    expect(out.f?.extNetworks).toEqual(["proxy"]);
  });

  it("splits typed and pasted lists, a network name may hold a space", async () => {
    const out: { f?: AppForm } = {};
    await using screen = await render(<Harness onForm={(f) => void (out.f = f)} />);
    const volumes = screen.getByRole("textbox", { name: "External volumes" });
    const networks = screen.getByRole("textbox", { name: "External networks" });
    const paste = (field: typeof volumes, text: string) => {
      const data = new DataTransfer();
      data.setData("text", text);
      field
        .element()
        .dispatchEvent(new ClipboardEvent("paste", { clipboardData: data, bubbles: true }));
    };
    await userEvent.click(volumes);
    await userEvent.keyboard("pgdata, media ");
    expect(out.f?.extVolumes).toEqual(["pgdata", "media"]);
    paste(volumes, "a, b\nc d");
    await expect.poll(() => out.f?.extVolumes).toEqual(["pgdata", "media", "a", "b", "c", "d"]);
    await userEvent.click(networks);
    await userEvent.keyboard("team net, proxy{Enter}  ");
    await userEvent.click(volumes);
    expect(out.f?.extNetworks).toEqual(["team net", "proxy"]);
    paste(networks, " x y , z\r\nw,");
    await expect.poll(() => out.f?.extNetworks).toEqual(["team net", "proxy", "x y", "z", "w"]);
  });
});
