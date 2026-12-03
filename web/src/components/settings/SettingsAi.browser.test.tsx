import { afterEach, beforeEach, describe, expect, it, vi } from "vite-plus/test";
import { render, type Screen } from "../../../test/render";
import { clickStill } from "../../../test/clickStill";
import SettingsAi from "./SettingsAi";

const conn = {
  id: "c1",
  name: "main",
  protocol: "openai",
  kind: "chat",
  key_set: true,
  model: "gpt",
  base_url: "",
};

const typesafe = {
  id: "c2",
  name: "jev",
  protocol: "decisions",
  kind: "decision",
  key_set: true,
  model: "jev-latest",
  base_url: "https://api.typesafe.ai/v1/systemone",
};

const sheet = () => document.querySelector<HTMLElement>('[data-slot="sheet-content"]');
let sent: { method: string; body: Record<string, unknown> }[] = [];
let list = [conn];

beforeEach(() => {
  sent = [];
  list = [conn];
  vi.stubGlobal("fetch", async (input: Request) => {
    const url = new URL(input.url);
    if (input.method !== "GET") {
      sent.push({ method: input.method, body: await input.clone().json() });
    }
    const body = url.pathname.endsWith("/ai") ? { connections: list, tasks: [] } : {};
    return new Response(JSON.stringify(body), {
      headers: { "Content-Type": "application/json" },
    });
  });
});
afterEach(() => vi.unstubAllGlobals());

async function assertSheet() {
  const el = await vi.waitFor(() => {
    expect(sheet()).not.toBeNull();
    return sheet()!;
  });
  expect(document.querySelector('[data-slot="dialog-content"]')).toBeNull();
  const buttons = [...el.querySelectorAll<HTMLElement>('[data-slot="sheet-footer"] button')];
  expect(buttons.map((b) => b.textContent)).toEqual(["Cancel", "Save"]);
  expect(buttons.map((b) => b.offsetHeight)).toEqual([32, 32]);
}

const chips = () => [...sheet()!.querySelectorAll<HTMLElement>("[data-chip]")];
const pressed = () =>
  chips()
    .filter((c) => c.getAttribute("aria-pressed") === "true")
    .map((c) => c.textContent);
const urlInput = () => sheet()!.querySelector<HTMLInputElement>("#ai-base")!;
const modelInput = () => sheet()!.querySelector<HTMLInputElement>("#ai-model")!;

describe("AI connection sheet", () => {
  const opens = {
    create: {
      open: (screen: Screen) => clickStill(screen.getByRole("button", { name: "Add connection" })),
      want: "",
    },
    edit: {
      open: async (screen: Screen) => {
        await clickStill(screen.getByRole("button", { name: "Actions" }));
        await clickStill(screen.getByRole("menuitem", { name: "Edit" }));
      },
      want: "main",
    },
  };

  it.each([
    ["create then edit", [opens.create, opens.edit]],
    ["edit then create", [opens.edit, opens.create]],
  ])("opens %s as a sheet; cancel drops the edit", async (_, steps) => {
    await using screen = await render(<SettingsAi />);
    await expect.element(screen.getByText("main", { exact: true })).toBeVisible();
    for (const s of steps) {
      await s.open(screen);
      await assertSheet();
      const name = screen.getByLabelText("Name", { exact: true });
      await expect.element(name).toHaveValue(s.want);
      await name.fill("changed");
      await expect.element(name).toHaveValue("changed");
      await clickStill(screen.getByRole("button", { name: "Cancel" }));
      await vi.waitFor(() => expect(sheet()).toBeNull());
    }
  });

  it("service presets follow the API type and fill the address", async () => {
    await using screen = await render(<SettingsAi />);
    await clickStill(screen.getByRole("button", { name: "Add connection" }));
    await assertSheet();
    const tile = (name: RegExp) => screen.getByRole("radio", { name });
    const chip = (name: string) => screen.getByRole("button", { name, exact: true });
    type Want = { chips: string[]; on: string[]; url: string; model: string; urlHint: string };
    const steps: { act: () => Promise<unknown>; want: Want }[] = [
      {
        act: async () => {},
        want: {
          chips: ["OpenRouter", "OpenAI", "Ollama on this server"],
          on: ["OpenRouter"],
          url: "",
          model: "",
          urlHint: "https://openrouter.ai/api/v1",
        },
      },
      {
        act: () => clickStill(chip("OpenAI")),
        want: {
          chips: ["OpenRouter", "OpenAI", "Ollama on this server"],
          on: ["OpenAI"],
          url: "https://api.openai.com/v1",
          model: "",
          urlHint: "https://openrouter.ai/api/v1",
        },
      },
      {
        act: () => clickStill(tile(/^Decision API/)),
        want: {
          chips: ["OpenRouter", "TypeSafe"],
          on: ["OpenRouter"],
          url: "",
          model: "",
          urlHint: "https://openrouter.ai/api/alpha/decisions",
        },
      },
      {
        act: () => clickStill(chip("TypeSafe")),
        want: {
          chips: ["OpenRouter", "TypeSafe"],
          on: ["TypeSafe"],
          url: "https://api.typesafe.ai/v1/systemone",
          model: "jev-latest",
          urlHint: "https://openrouter.ai/api/alpha/decisions",
        },
      },
      {
        act: () => clickStill(tile(/^Anthropic/)),
        want: {
          chips: ["Anthropic"],
          on: ["Anthropic"],
          url: "",
          model: "",
          urlHint: "https://api.anthropic.com",
        },
      },
      {
        act: () => clickStill(tile(/^Decision API/)),
        want: {
          chips: ["OpenRouter", "TypeSafe"],
          on: ["OpenRouter"],
          url: "",
          model: "",
          urlHint: "https://openrouter.ai/api/alpha/decisions",
        },
      },
      {
        act: () =>
          screen.getByLabelText("Endpoint URL").fill("https://gw.example.com/v1/systemone"),
        want: {
          chips: ["OpenRouter", "TypeSafe"],
          on: [],
          url: "https://gw.example.com/v1/systemone",
          model: "",
          urlHint: "https://openrouter.ai/api/alpha/decisions",
        },
      },
      {
        act: () => clickStill(chip("TypeSafe")),
        want: {
          chips: ["OpenRouter", "TypeSafe"],
          on: ["TypeSafe"],
          url: "https://api.typesafe.ai/v1/systemone",
          model: "jev-latest",
          urlHint: "https://openrouter.ai/api/alpha/decisions",
        },
      },
      {
        act: () => clickStill(chip("OpenRouter")),
        want: {
          chips: ["OpenRouter", "TypeSafe"],
          on: ["OpenRouter"],
          url: "",
          model: "",
          urlHint: "https://openrouter.ai/api/alpha/decisions",
        },
      },
      {
        act: () => screen.getByLabelText("Model").fill("my/model"),
        want: {
          chips: ["OpenRouter", "TypeSafe"],
          on: ["OpenRouter"],
          url: "",
          model: "my/model",
          urlHint: "https://openrouter.ai/api/alpha/decisions",
        },
      },
      {
        act: () => clickStill(chip("TypeSafe")),
        want: {
          chips: ["OpenRouter", "TypeSafe"],
          on: ["TypeSafe"],
          url: "https://api.typesafe.ai/v1/systemone",
          model: "my/model",
          urlHint: "https://openrouter.ai/api/alpha/decisions",
        },
      },
    ];
    for (const [i, s] of steps.entries()) {
      await s.act();
      await vi.waitFor(() => {
        const got = {
          chips: chips().map((c) => c.textContent),
          on: pressed(),
          url: urlInput().value,
          model: modelInput().value,
          urlHint: urlInput().placeholder,
        };
        expect({ step: i, ...got }).toEqual({ step: i, ...s.want });
      });
      expect(pressed().length).toBeLessThanOrEqual(1);
    }
    await clickStill(screen.getByRole("button", { name: "Save" }));
    await vi.waitFor(() => expect(sent.length).toBe(1));
    expect(sent[0]).toEqual({
      method: "POST",
      body: {
        name: "TypeSafe",
        protocol: "decisions",
        base_url: "https://api.typesafe.ai/v1/systemone",
        model: "my/model",
      },
    });
  });

  it("an edit keeps the key only while the address stays the same", async () => {
    list = [typesafe];
    await using screen = await render(<SettingsAi />);
    await expect
      .element(screen.getByText("Decision API · TypeSafe · jev-latest", { exact: true }))
      .toBeVisible();
    await clickStill(screen.getByRole("button", { name: "Actions" }));
    await clickStill(screen.getByRole("menuitem", { name: "Edit" }));
    await assertSheet();
    const keep = "Leave empty to keep the stored key.";
    const drop = "Stored encrypted and never shown again.";
    const chip = (name: string) => screen.getByRole("button", { name, exact: true });
    const steps: { act: () => Promise<unknown>; on: string[]; hint: string }[] = [
      { act: async () => {}, on: ["TypeSafe"], hint: keep },
      { act: () => clickStill(chip("OpenRouter")), on: ["OpenRouter"], hint: drop },
      { act: () => clickStill(chip("TypeSafe")), on: ["TypeSafe"], hint: keep },
      {
        act: () =>
          screen.getByLabelText("Endpoint URL").fill("https://api.typesafe.ai/v1/systemone/"),
        on: ["TypeSafe"],
        hint: keep,
      },
      {
        act: () => clickStill(screen.getByRole("radio", { name: /^OpenAI-compatible/ })),
        on: ["OpenRouter"],
        hint: drop,
      },
      {
        act: () => clickStill(screen.getByRole("radio", { name: /^Decision API/ })),
        on: ["OpenRouter"],
        hint: drop,
      },
      { act: () => clickStill(chip("TypeSafe")), on: ["TypeSafe"], hint: keep },
    ];
    for (const [i, s] of steps.entries()) {
      await s.act();
      await vi.waitFor(() => {
        expect({ step: i, on: pressed(), keep: sheet()!.textContent!.includes(keep) }).toEqual({
          step: i,
          on: s.on,
          keep: s.hint === keep,
        });
      });
    }
    const model = screen.getByLabelText("Model");
    await expect.element(model).toHaveValue("jev-latest");
    await model.fill("");
    await expect.element(model).toHaveAttribute("placeholder", "typesafe/jev-1.14");
  });
});
