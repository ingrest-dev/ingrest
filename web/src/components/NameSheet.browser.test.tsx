import { useState } from "react";
import { expect, it } from "vite-plus/test";
import { page, userEvent } from "vite-plus/test/browser";
import { ApiError } from "@/api/http";
import { Button } from "@/components/ui/button";
import { render } from "../../test/render";
import NameSheet from "./NameSheet";

const invalid = (location: string, message: string) =>
  new ApiError({
    status: 422,
    title: "Unprocessable Entity",
    errors: [{ location, message }],
  } as ConstructorParameters<typeof ApiError>[0]);

type Step = (name: string) => Promise<unknown>;
const steps: Step[] = [];
const saved: string[] = [];

function Harness() {
  const [open, setOpen] = useState(false);
  const [current, setCurrent] = useState("web-1");
  return (
    <>
      <Button onClick={() => setOpen(true)}>Open</Button>
      <NameSheet
        open={open}
        onOpenChange={setOpen}
        id="host"
        title="Rename"
        hint="Pick a name"
        label="Name"
        current={current}
        onSave={async (name) => {
          const step = steps.shift();
          if (!step) throw new Error("unexpected save");
          await step(name);
          saved.push(name);
          setCurrent(name);
        }}
      />
    </>
  );
}

it("keeps errors, busy state and the draft consistent across saves", async () => {
  await using screen = await render(<Harness />);
  const input = () => page.getByLabelText("Name", { exact: true });
  const save = () => page.getByRole("button", { name: /Save/ });
  const alert = () => document.querySelector("[role=dialog] [data-slot=alert]")?.textContent ?? "";
  const fieldError = () =>
    document.querySelector("[role=dialog] [data-slot=field-error]")?.textContent ?? "";

  await screen.getByRole("button", { name: "Open" }).click();
  await expect.element(input()).toHaveValue("web-1");
  await expect.element(save()).toBeDisabled();
  await userEvent.fill(input(), "  ");
  await expect.element(save()).toBeDisabled();

  await userEvent.fill(input(), " web-2 ");
  steps.push(() => Promise.reject(invalid("body.name", "name is taken")));
  await save().click();
  await expect.poll(fieldError).toBe("name is taken");
  expect(alert()).toBe("");

  steps.push(() => Promise.reject(invalid("body.domain", "domain is not set")));
  await save().click();
  await expect.poll(alert).toContain("domain is not set");
  expect(fieldError()).toBe("");

  steps.push(() => Promise.reject(new Error("sudo canceled")));
  await save().click();
  await expect.element(save()).toBeEnabled();
  expect(alert()).toBe("");
  expect(fieldError()).toBe("");
  await expect.element(input()).toHaveValue(" web-2 ");

  let finish = () => {};
  steps.push(() => new Promise<void>((r) => (finish = r)));
  await save().click();
  await expect.element(save()).toBeDisabled();
  await expect.element(page.getByRole("button", { name: "Cancel" })).toBeDisabled();
  finish();
  await expect.poll(() => document.querySelector("[role=dialog]")).toBeNull();
  expect(saved).toEqual(["web-2"]);

  await screen.getByRole("button", { name: "Open" }).click();
  await expect.element(input()).toHaveValue("web-2");
  await expect.element(save()).toBeDisabled();
  expect(alert()).toBe("");
  expect(steps).toEqual([]);
});
