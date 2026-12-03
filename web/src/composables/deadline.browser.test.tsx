import { useState } from "react";
import { expect, it } from "vite-plus/test";
import { Button } from "@/components/ui/button";
import { render } from "../../test/render";
import { useDeadline } from "./deadline";

function Harness() {
  const [deadline, setDeadline] = useState<string>();
  const [expired, setExpired] = useState(0);
  const left = useDeadline(deadline, () => setExpired((n) => n + 1));
  return (
    <>
      <Button onClick={() => setDeadline(new Date(Date.now() + 1800).toISOString())}>Start</Button>
      <Button onClick={() => setDeadline(new Date(Date.now() - 1000).toISOString())}>Past</Button>
      <Button onClick={() => setDeadline(undefined)}>Clear</Button>
      <output aria-label="left">{left}</output>
      <output aria-label="expired">{expired}</output>
    </>
  );
}

it("counts down to zero and reports the expiry once per deadline", async () => {
  await using screen = await render(<Harness />);
  const left = () => Number(screen.getByLabelText("left").element().textContent);
  const expired = () => Number(screen.getByLabelText("expired").element().textContent);
  expect(left()).toBe(0);

  await screen.getByRole("button", { name: "Start" }).click();
  await expect.poll(left).toBe(2);
  await expect.poll(left).toBe(0);
  await expect.poll(expired).toBe(1);
  await new Promise((r) => setTimeout(r, 1200));
  expect(expired()).toBe(1);

  await screen.getByRole("button", { name: "Past" }).click();
  await new Promise((r) => setTimeout(r, 1200));
  expect(left()).toBe(0);
  expect(expired()).toBe(1);

  await screen.getByRole("button", { name: "Start" }).click();
  await expect.poll(left).toBeGreaterThan(0);
  await screen.getByRole("button", { name: "Clear" }).click();
  await expect.poll(left).toBe(0);
  await new Promise((r) => setTimeout(r, 2200));
  expect(expired()).toBe(1);
});
