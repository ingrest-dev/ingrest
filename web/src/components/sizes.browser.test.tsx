import { describe, expect, it } from "vite-plus/test";
import { useState } from "react";
import { Search } from "lucide-react";
import FormFooter from "@/components/FormFooter";
import FormSection from "@/components/FormSection";
import ListCard from "@/components/ListCard";
import SegmentedControl from "@/components/SegmentedControl";
import SettingRow from "@/components/SettingRow";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group";
import { act, render } from "../../test/render";

const options = [
  { value: "branch", label: "Branch push" },
  { value: "tag", label: "Tag push" },
  { value: "manual", label: "Manual" },
];

function Form() {
  const [mode, setMode] = useState("branch");
  const [dirty, setDirty] = useState(false);
  return (
    <FormSection
      title="Source"
      description="Where the app comes from."
      footer={
        <FormFooter dirty={dirty} onSave={() => setDirty(false)} onCancel={() => setDirty(false)} />
      }
    >
      <div data-row="toolbar" className="flex items-center gap-3">
        <InputGroup className="w-72">
          <InputGroupAddon>
            <Search />
          </InputGroupAddon>
          <InputGroupInput placeholder="Search" aria-label="Search" />
        </InputGroup>
        <SegmentedControl
          value={mode}
          onValueChange={(v) => {
            setMode(v);
            setDirty(true);
          }}
          options={options}
        />
        <Select defaultValue="a">
          <SelectTrigger aria-label="Pick">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="a">Alpha</SelectItem>
          </SelectContent>
        </Select>
        <Button variant="outline">Check</Button>
      </div>
      <Field>
        <FieldLabel htmlFor="name">App name</FieldLabel>
        <Input id="name" onChange={() => setDirty(true)} />
        <FieldDescription>Container and directory name, cannot change</FieldDescription>
      </Field>
      <SettingRow label="Timeout" hint="How long a request may take">
        <Input aria-label="Timeout" className="w-32" />
      </SettingRow>
    </FormSection>
  );
}

function controls(root: HTMLElement) {
  const row = root.querySelector<HTMLElement>("[data-row=toolbar]")!;
  return ([...row.children] as HTMLElement[]).filter((e) => e.dataset.slot);
}

function check(root: HTMLElement) {
  const items = controls(root);
  const heights = new Set(items.map((e) => e.getBoundingClientRect().height));
  expect([...heights]).toEqual([32]);
  const trigger = root.querySelector<HTMLElement>("[data-slot=tabs-trigger]")!;
  const select = root.querySelector<HTMLElement>("[data-slot=select-trigger]")!;
  const button = items.at(-1)!;
  for (const el of [trigger, select, button]) expect(getComputedStyle(el).fontSize).toBe("14px");
  for (const sel of ["[data-slot=field-description]", "label + span"])
    for (const el of root.querySelectorAll<HTMLElement>(sel))
      expect(getComputedStyle(el).fontSize).toBe("14px");
  for (const b of root.querySelectorAll<HTMLElement>("[data-slot=button]"))
    expect(b.getBoundingClientRect().height).toBe(32);
}

describe("Nova sizes", () => {
  it("keeps controls of one form at one height and text at 14 px through edits", async () => {
    await using screen = await render(<Form />);
    const root = screen.container;
    check(root);
    await act(() => root.querySelectorAll<HTMLElement>("[data-slot=tabs-trigger]")[1]!.click());
    check(root);
    expect(root.querySelectorAll("[data-slot=button]").length).toBeGreaterThan(1);
    const cancel = [...root.querySelectorAll<HTMLElement>("[data-slot=button]")].find((b) =>
      /cancel/i.test(b.textContent ?? ""),
    )!;
    await act(() => cancel.click());
    check(root);
    await act(() => root.querySelectorAll<HTMLElement>("[data-slot=tabs-trigger]")[2]!.click());
    check(root);
  });

  it("gives section descriptions and section actions Nova sizes", async () => {
    await using screen = await render(
      <ListCard
        title="Upstreams"
        description="Servers the site proxies to."
        action={<Button variant="outline">Add</Button>}
      >
        <div />
      </ListCard>,
    );
    const desc = [...screen.container.querySelectorAll("p")].find((p) =>
      p.textContent?.startsWith("Servers"),
    )!;
    expect(getComputedStyle(desc).fontSize).toBe("14px");
    const add = screen.container.querySelector<HTMLElement>("[data-slot=button]")!;
    expect(add.getBoundingClientRect().height).toBe(32);
  });
});
