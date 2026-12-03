import { useState } from "react";
import { expect, it } from "vite-plus/test";
import { render } from "../../test/render";
import FormActions from "./FormActions";

function Host({ onCancel }: { onCancel: () => void }) {
  const [busy, setBusy] = useState(false);
  const [name, setName] = useState("");
  const [sent, setSent] = useState<string[]>([]);
  return (
    <>
      <form
        id="f"
        onSubmit={(e) => {
          e.preventDefault();
          setSent((s) => [...s, name]);
          setBusy(true);
        }}
      >
        <input aria-label="Name" value={name} onChange={(e) => setName(e.target.value)} />
      </form>
      <button type="button" onClick={() => setBusy(false)}>
        done
      </button>
      <output aria-label="sent">{sent.join(",")}</output>
      <FormActions form="f" busy={busy} disabled={!name.trim()} onCancel={onCancel}>
        Create
      </FormActions>
    </>
  );
}

it("submits the form by id and locks both buttons while busy", async () => {
  let cancels = 0;
  await using screen = await render(<Host onCancel={() => cancels++} />);
  const cancel = screen.getByRole("button", { name: "Cancel" });
  const create = screen.getByRole("button", { name: /Create/ });
  const state = () => [
    cancel.element().hasAttribute("disabled"),
    create.element().hasAttribute("disabled"),
    screen.getByLabelText("sent").element().textContent,
  ];

  await expect.poll(state).toEqual([false, true, ""]);
  await cancel.click();
  expect(cancels).toBe(1);

  await screen.getByLabelText("Name").fill("web");
  await expect.poll(state).toEqual([false, false, ""]);
  await create.click();
  await expect.poll(state).toEqual([true, true, "web"]);

  await screen.getByRole("button", { name: "done" }).click();
  await expect.poll(state).toEqual([false, false, "web"]);
  await create.click();
  await expect.poll(state).toEqual([true, true, "web,web"]);
  expect(cancels).toBe(1);
});
