import { useState } from "react";
import { expect, it } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { render } from "../../test/render";
import ChoiceTile, { ChoiceGroup } from "./ChoiceTile";

function Kinds() {
  const [kind, setKind] = useState<"telegram" | "ntfy" | "email" | "webhook">("telegram");
  return (
    <>
      <ChoiceGroup
        value={kind}
        onValueChange={setKind}
        aria-label="Channel"
        className="grid-cols-2"
      >
        <ChoiceTile value="telegram" label="Telegram" sub="Bot" />
        <ChoiceTile value="ntfy" label="ntfy" sub="Push" />
        <ChoiceTile value="email" label="Email" sub="SMTP" disabled />
        <ChoiceTile value="webhook" label="Webhook" sub="JSON" />
      </ChoiceGroup>
      <output data-testid="kind">{kind}</output>
    </>
  );
}

it("is one radio group: one checked tile, its mark, keyboard and clicks agree", async () => {
  await using screen = await render(<Kinds />);
  const group = screen.getByRole("radiogroup", { name: "Channel" });
  await expect.element(group).toBeVisible();
  const radios = () => [...group.element().querySelectorAll<HTMLElement>("[role=radio]")];
  const check = (want: string) => {
    const on = radios().filter((r) => r.getAttribute("aria-checked") === "true");
    expect(on.map((r) => r.querySelector(".text-sm")!.textContent)).toEqual([want]);
    for (const r of radios()) {
      const marked = !!r.querySelector("svg.lucide-check");
      expect(marked, r.textContent!).toBe(r.getAttribute("aria-checked") === "true");
    }
    expect(screen.getByTestId("kind").element().textContent).toBe(want.toLowerCase());
  };
  expect(radios()).toHaveLength(4);
  check("Telegram");
  await userEvent.click(screen.getByRole("radio", { name: /ntfy/ }));
  check("ntfy");
  await userEvent.keyboard("{ArrowRight}");
  check("Webhook");
  await userEvent.keyboard("{ArrowLeft}");
  check("ntfy");
  await userEvent.click(screen.getByRole("radio", { name: /Email/ }), { force: true });
  check("ntfy");
  expect(
    radios()[2]!.hasAttribute("disabled") || radios()[2]!.getAttribute("aria-disabled") === "true",
  ).toBe(true);
  await userEvent.click(screen.getByRole("radio", { name: /Telegram/ }));
  check("Telegram");
});
