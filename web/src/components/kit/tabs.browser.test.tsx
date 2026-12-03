import { useState } from "react";
import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { queryClient } from "@/queryClient";
import { describe, expect, it, vi } from "vite-plus/test";
import { userEvent } from "vite-plus/test/browser";
import { act, render } from "../../../test/render";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "./tabs";

function Area({ initial, hold }: { initial: string; hold?: boolean }) {
  const [tab, setTab] = useState(initial);
  return (
    <Tabs value={tab} onValueChange={setTab} hold={hold}>
      <TabsList>
        <TabsTrigger value="rules">Rules</TabsTrigger>
        <TabsTrigger value="log">Log</TabsTrigger>
      </TabsList>
      <TabsContent value="rules">Rules panel</TabsContent>
      <TabsContent value="log">Log panel</TabsContent>
    </Tabs>
  );
}

let release: (v: string) => void = () => {};
const gate = new Promise<string>((r) => (release = r));

function Slow() {
  const q = useQuery({ queryKey: ["kit-tabs-slow"], queryFn: () => gate });
  return q.data ?? null;
}

function HeldArea() {
  const [tab, setTab] = useState("rules");
  return (
    <Tabs value={tab} onValueChange={setTab}>
      <TabsList>
        <TabsTrigger value="rules">Rules</TabsTrigger>
        <TabsTrigger value="log">Log</TabsTrigger>
      </TabsList>
      <TabsContent value="rules">Rules panel</TabsContent>
      <TabsContent value="log">
        <QueryClientProvider client={queryClient}>
          <Slow />
        </QueryClientProvider>
      </TabsContent>
    </Tabs>
  );
}

const visiblePanels = (root: HTMLElement) =>
  [...root.querySelectorAll<HTMLElement>("[role=tabpanel]")]
    .filter((p) => !p.hidden && p.offsetParent !== null)
    .map((p) => p.textContent);

describe("kit Tabs", () => {
  it("keeps the old panel alone on screen until the new one has loaded", async () => {
    vi.useFakeTimers({ toFake: ["Date"] });
    try {
      await using screen = await render(<HeldArea />);
      const seen: (string | null)[][] = [];
      const record = () => {
        const now = visiblePanels(screen.container);
        if (JSON.stringify(now) !== JSON.stringify(seen.at(-1))) seen.push(now);
      };
      record();
      const observer = new MutationObserver(record);
      observer.observe(screen.container, {
        subtree: true,
        childList: true,
        attributes: true,
        characterData: true,
      });
      try {
        await userEvent.click(screen.getByRole("tab", { name: "Log" }));
        await expect
          .poll(() => queryClient.getQueryState(["kit-tabs-slow"])?.fetchStatus)
          .toBe("fetching");
        const rules = () =>
          [...screen.container.querySelectorAll<HTMLElement>("[role=tabpanel]")].find(
            (p) => p.textContent === "Rules panel",
          );
        await expect.poll(() => rules()?.classList.contains("opacity-60")).toBe(true);
        await new Promise((r) => setTimeout(r, 700));
        record();
        expect(seen).toEqual([["Rules panel"]]);
        release("Log loaded");
        await expect.poll(() => visiblePanels(screen.container)).toEqual(["Log loaded"]);
      } finally {
        observer.disconnect();
      }
      record();
      expect(seen).toEqual([["Rules panel"], ["Log loaded"]]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("switches panels on click and keeps one visible", async () => {
    await using screen = await render(<Area initial="rules" />);
    await expect.element(screen.getByText("Rules panel")).toBeVisible();
    await userEvent.click(screen.getByRole("tab", { name: "Log" }));
    await expect.element(screen.getByText("Log panel")).toBeVisible();
    await expect.element(screen.getByText("Rules panel")).not.toBeInTheDocument();
    await expect
      .element(screen.getByRole("tab", { name: "Log" }))
      .toHaveAttribute("aria-selected", "true");
  });

  it("swaps panels in the same frame without hold", async () => {
    function Driven() {
      const [tab, setTab] = useState("rules");
      return (
        <>
          {["rules", "log"].map((v) => (
            <button key={v} type="button" data-pick={v} onClick={() => setTab(v)} />
          ))}
          <Tabs value={tab} onValueChange={setTab} hold={false}>
            <TabsList>
              <TabsTrigger value="rules">Rules</TabsTrigger>
              <TabsTrigger value="log">Log</TabsTrigger>
            </TabsList>
            <TabsContent value="rules">Rules panel</TabsContent>
            <TabsContent value="log">Log panel</TabsContent>
          </Tabs>
        </>
      );
    }
    await using screen = await render(<Driven />);
    const pick = (v: string) =>
      screen.container.querySelector<HTMLButtonElement>(`[data-pick="${v}"]`)!.click();
    for (const [next, want] of [
      ["log", "Log panel"],
      ["rules", "Rules panel"],
      ["log", "Log panel"],
    ]) {
      await act(() => pick(next!));
      expect(visiblePanels(screen.container)).toEqual([want]);
    }
  });

  it("activates a tab with arrow keys", async () => {
    await using screen = await render(<Area initial="rules" />);
    await userEvent.click(screen.getByRole("tab", { name: "Rules" }));
    await userEvent.keyboard("{ArrowRight}");
    await expect.element(screen.getByText("Log panel")).toBeVisible();
  });

  it("selects no tab when the value matches none", async () => {
    await using screen = await render(<Area initial="missing" />);
    for (const name of ["Rules", "Log"])
      await expect
        .element(screen.getByRole("tab", { name }))
        .toHaveAttribute("aria-selected", "false");
  });
});
