import { afterEach, describe, expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { Cog, Server, Settings, User, UserRound } from "lucide-react";
import SegmentedControl from "@/components/SegmentedControl";
import SideTabs from "@/components/SideTabs";
import { TabsContent, TabsList, TabsTrigger, Tabs } from "@/components/kit/tabs";
import { render } from "../../test/render";

describe("SideTabs", () => {
  it("keeps horizontal controls inside a side tab horizontal", async () => {
    await using screen = await render(
      <SideTabs
        value="a"
        items={[
          { value: "a", label: "A", icon: User },
          { value: "b", label: "B", icon: Settings },
        ]}
      >
        <TabsContent value="a">
          <SegmentedControl
            value="1"
            options={[
              { value: "1", label: "One" },
              { value: "2", label: "Two" },
            ]}
          />
          <Tabs value="x">
            <TabsList variant="line">
              <TabsTrigger value="x">X</TabsTrigger>
              <TabsTrigger value="y">Y</TabsTrigger>
            </TabsList>
          </Tabs>
        </TabsContent>
      </SideTabs>,
    );
    const lists = screen.container.querySelectorAll("[data-slot=tabs-list]");
    expect(lists).toHaveLength(2);
    for (const list of lists) {
      const [a, b] = [...list.children].map((e) => e.getBoundingClientRect());
      expect(a!.top).toBe(b!.top);
      expect(a!.right).toBeLessThanOrEqual(b!.left);
    }
  });
});

afterEach(() => page.viewport(1440, 900));

const items = [
  { value: "profile", label: "Profile", icon: UserRound, group: "Account" },
  { value: "security", label: "Security", icon: UserRound, group: "Account" },
  { value: "system", label: "System", icon: Server, group: "Server" },
  { value: "services", label: "Services", icon: Cog, group: "Server" },
  { value: "plain", label: "Plain", icon: Cog },
];

const order = (root: HTMLElement) =>
  [...root.querySelectorAll("[data-slot=side-tabs] > *")]
    .filter((e) => getComputedStyle(e).display !== "none")
    .map((e) =>
      e.getAttribute("data-slot") === "side-tabs-group" ? `# ${e.textContent}` : e.textContent,
    );

it("heads each group once on wide screens and hides headings in the phone strip", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<SideTabs value="system" items={items} />);
  expect(order(screen.container)).toEqual([
    "# Account",
    "Profile",
    "Security",
    "# Server",
    "System",
    "Services",
    "Plain",
  ]);
  const heads = [...screen.container.querySelectorAll("[data-slot=side-tabs-group]")];
  expect(heads.map((h) => getComputedStyle(h).paddingTop)).toEqual(["0px", "16px"]);
  expect(screen.container.querySelector("[aria-selected=true]")?.textContent).toBe("System");

  await page.viewport(414, 800);
  await expect
    .poll(() => order(screen.container))
    .toEqual(["Profile", "Security", "System", "Services", "Plain"]);
});

it("scrolls the phone strip to the active tab", async () => {
  await page.viewport(414, 800);
  const many = Array.from({ length: 12 }, (_, i) => ({
    value: `t${i}`,
    label: `Section ${i}`,
    icon: Cog,
  }));
  const visible = (value: string) => {
    const list = document.querySelector("[data-slot=side-tabs]")!.getBoundingClientRect();
    const tab = [...document.querySelectorAll("[role=tab]")]
      .find((t) => t.textContent === `Section ${value.slice(1)}`)!
      .getBoundingClientRect();
    return tab.left >= list.left && tab.right <= list.right;
  };
  await using screen = await render(<SideTabs value="t10" items={many} />);
  await expect.poll(() => visible("t10")).toBe(true);
  await screen.rerender(<SideTabs value="t1" items={many} />);
  await expect.poll(() => visible("t1")).toBe(true);
});

it("keeps a long section list within a short desktop screen", async () => {
  await page.viewport(1440, 600);
  const many = Array.from({ length: 20 }, (_, i) => ({
    value: `t${i}`,
    label: `Section ${i}`,
    icon: Cog,
    group: i < 10 ? "One" : "Two",
  }));
  await using screen = await render(<SideTabs value="t19" items={many} />);
  const list = screen.container.querySelector<HTMLElement>("[data-slot=side-tabs]")!;
  const content = () => {
    const style = getComputedStyle(list);
    return {
      top: list.getBoundingClientRect().top + parseFloat(style.paddingTop),
      bottom: list.getBoundingClientRect().bottom - parseFloat(style.paddingBottom),
    };
  };
  await expect.poll(() => content().bottom).toBeLessThanOrEqual(600 - 16);
  expect(list.scrollHeight).toBeGreaterThan(list.clientHeight);
  expect(getComputedStyle(list).overflowY).toBe("auto");
});
