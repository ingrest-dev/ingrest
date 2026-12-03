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
