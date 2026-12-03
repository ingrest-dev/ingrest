import { Box, Cpu, Database, Network } from "lucide-react";
import { expect, it } from "vite-plus/test";
import { page } from "vite-plus/test/browser";
import { useRoute, useRouter } from "@/lib/nav";
import { render } from "../../test/render";
import EntityLayout from "./EntityLayout";
import EntitySwitcher from "./EntitySwitcher";
import SectionNav from "./SectionNav";

type Key = "one" | "two" | "three" | "four";

function Where() {
  return <output data-testid="where">{useRoute().fullPath}</output>;
}

function Demo() {
  const route = useRoute();
  const router = useRouter();
  const value = (route.hash.slice(1) || "one") as Key;
  return (
    <>
      <Where />
      <EntityLayout
        back={{ label: "All things", to: "/things" }}
        section={value}
        switcher={
          <EntitySwitcher
            label="Switch thing"
            value={route.path.split("/")[2] ?? "a"}
            subtitle="Container · :5432"
            items={[
              { key: "a", label: "alpha", meta: "18.1", tone: "ok" },
              { key: "b", label: "beta", meta: "17.6", tone: "off" },
            ]}
            to={(key) => ({ path: `/things/${key}`, hash: route.hash })}
          />
        }
        nav={
          <SectionNav<Key>
            label="Sections"
            value={value}
            onSelect={(k) => void router.replace({ query: route.query, hash: `#${k}` })}
            items={[
              { key: "one", icon: Database, label: "One", count: 4, heading: "Data" },
              { key: "two", icon: Box, label: "Two" },
              { key: "three", icon: Cpu, label: "Three", hint: "WAL-G", heading: "Parts" },
              {
                key: "four",
                icon: Network,
                label: "Four",
                hint: "PgBouncer",
                disabled: true,
                title: "Only managed",
              },
            ]}
          />
        }
      >
        <p>content of {value}</p>
      </EntityLayout>
    </>
  );
}

function where() {
  return document.querySelector("[data-testid=where]")!.textContent;
}

it("keeps the section in the hash, skips disabled sections and switches with the hash", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(<Demo />, { path: "/things/a?settings=tuning#two" });
  const nav = screen.getByRole("navigation", { name: "Sections" });
  const current = () =>
    nav.element().querySelector("[aria-current=page]")?.getAttribute("data-key");
  await expect.element(screen.getByText("content of two")).toBeVisible();
  expect(current()).toBe("two");
  await expect.element(nav.getByText("Data")).toBeVisible();
  await expect.element(nav.getByText("Parts")).toBeVisible();
  await expect.element(nav.getByText("WAL-G")).toBeVisible();

  await nav.getByRole("button", { name: /^One/ }).click();
  await expect.poll(where).toBe("/things/a?settings=tuning#one");
  expect(current()).toBe("one");

  const four = nav.getByRole("button", { name: /^Four/ });
  await expect.element(four).toBeDisabled();
  expect(four.element().getAttribute("title")).toBe("Only managed");
  (four.element() as HTMLElement).click();
  expect(where()).toBe("/things/a?settings=tuning#one");
  expect(current()).toBe("one");

  await nav.getByRole("button", { name: /^Three/ }).click();
  await expect.poll(where).toBe("/things/a?settings=tuning#three");

  await screen.getByRole("button", { name: "Switch thing" }).click();
  await page.getByRole("menuitem", { name: /beta/ }).click();
  await expect.poll(where).toBe("/things/b#three");
  expect(current()).toBe("three");
  await expect.element(screen.getByText("content of three")).toBeVisible();

  const back = screen.getByRole("link", { name: "All things" });
  expect(back.element().getAttribute("href")).toBe("/things");
});

it("puts the section column to the left on desktop and on top on phones", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <div className="flex h-[600px] flex-col">
      <Demo />
    </div>,
    { path: "/things/a#one" },
  );
  const column = () => screen.container.querySelector<HTMLElement>("[data-slot=entity-column]")!;
  const main = () => screen.container.querySelector<HTMLElement>("main")!;
  await expect.element(screen.getByText("content of one")).toBeVisible();
  expect(column().getBoundingClientRect().width).toBe(248);
  expect(getComputedStyle(column()).borderRightWidth).toBe("1px");
  expect(main().getBoundingClientRect().left).toBe(column().getBoundingClientRect().right);
  const nav = screen.getByRole("navigation", { name: "Sections" }).element() as HTMLElement;
  expect(getComputedStyle(nav).position).not.toBe("sticky");
  expect(getComputedStyle(nav).flexDirection).toBe("column");

  await page.viewport(414, 800);
  try {
    await expect.poll(() => getComputedStyle(nav).flexDirection).toBe("row");
    expect(main().getBoundingClientRect().top).toBeGreaterThanOrEqual(
      column().getBoundingClientRect().bottom,
    );
    expect(column().getBoundingClientRect().width).toBe(main().getBoundingClientRect().width);
    const tops = [...nav.querySelectorAll<HTMLElement>("[data-key]")].map(
      (b) => b.getBoundingClientRect().top,
    );
    expect(new Set(tops).size).toBe(1);
    await expect.element(screen.getByText("Data")).not.toBeVisible();
    expect(nav.scrollWidth).toBeGreaterThanOrEqual(nav.clientWidth);
  } finally {
    await page.viewport(1440, 900);
  }
});

it("keeps the old divider groups of entity pages without headings", async () => {
  await page.viewport(1440, 900);
  await using screen = await render(
    <SectionNav
      label="Sections"
      value="a"
      onSelect={() => {}}
      items={[
        { key: "a", icon: Box, label: "A" },
        { key: "b", icon: Box, label: "B", group: true },
      ]}
    />,
  );
  const nav = screen.getByRole("navigation", { name: "Sections" }).element() as HTMLElement;
  await expect.element(screen.getByRole("button", { name: "A" })).toBeVisible();
  expect(getComputedStyle(nav).position).toBe("sticky");
  expect(nav.querySelectorAll("span[aria-hidden]")).toHaveLength(1);
  expect(nav.textContent).toBe("AB");
});

it("scrolls the new section to the top on phones, where the whole layout scrolls", async () => {
  await page.viewport(414, 600);
  try {
    await using screen = await render(
      <div className="flex h-[600px] flex-col">
        <Demo />
        <div />
      </div>,
      { path: "/things/a#one" },
    );
    await expect.element(screen.getByText("content of one")).toBeVisible();
    const root = screen.container.querySelector<HTMLElement>("[data-slot=entity-layout]")!;
    const main = root.querySelector("main")!;
    main.style.minHeight = "2000px";
    root.scrollTo({ top: 500 });
    await expect.poll(() => root.scrollTop).toBe(500);
    (screen.getByRole("button", { name: /^Two/ }).element() as HTMLElement).click();
    await expect.element(screen.getByText("content of two")).toBeInTheDocument();
    await expect.poll(() => root.scrollTop).toBe(0);
  } finally {
    await page.viewport(1440, 900);
  }
});
