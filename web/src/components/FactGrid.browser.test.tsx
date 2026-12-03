import { afterEach, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { render } from "../../test/render";
import FactGrid from "./FactGrid";

afterEach(() => page.viewport(1440, 900));

const facts = [
  { k: "Driver", v: "bridge" },
  { k: "Subnet", v: "172.18.0.0/16", mono: true },
  { k: "Gateway", v: "172.18.0.1", mono: true },
  { k: "Created", v: "a very long relative date that cannot fit in one narrow column" },
  { k: "Scope", v: "local" },
];

function layout() {
  const grid = document.querySelector('[data-slot="fact-grid"]')!;
  const cells = [...grid.children];
  const firstRow = cells.filter(
    (c) =>
      Math.round(c.getBoundingClientRect().top) ===
      Math.round(cells[0]!.getBoundingClientRect().top),
  );
  const values = [...grid.querySelectorAll("dd")];
  return {
    cols: firstRow.length,
    sizes: values.map((v) => getComputedStyle(v).fontSize),
    labels: [...grid.querySelectorAll("dt")].map((d) => getComputedStyle(d).fontSize),
    fits: values.every(
      (v) => v.getBoundingClientRect().right <= grid.getBoundingClientRect().right,
    ),
    ellipsis: getComputedStyle(values[3]!).textOverflow,
  };
}

it("lays facts out in fixed columns with text-sm values on every width", async () => {
  for (const [w, columns, cols] of [
    [400, 4, 2],
    [1440, 4, 4],
    [400, 5, 3],
    [1440, 5, 5],
  ] as const) {
    await page.viewport(w, 800);
    await using screen = await render(<FactGrid items={facts} columns={columns} />);
    await expect.element(screen.getByText("bridge")).toBeVisible();
    expect(layout()).toEqual({
      cols,
      sizes: ["14px", "12px", "12px", "14px", "14px"],
      labels: Array(5).fill("12px"),
      fits: true,
      ellipsis: "ellipsis",
    });
  }
});

it("text and number values carry their own tooltip, elements only an explicit one", async () => {
  await using screen = await render(
    <FactGrid
      items={[
        { k: "Name", v: "edge" },
        { k: "Count", v: 42 },
        { k: "Node", v: <b>x</b> },
        { k: "Hint", v: <b>y</b>, title: "full" },
      ]}
    />,
  );
  const dd = [...screen.container.querySelectorAll("dd")];
  expect(dd.map((d) => d.getAttribute("title"))).toEqual(["edge", "42", null, "full"]);
});
