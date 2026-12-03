import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { renderToString } from "react-dom/server";
import { expect, test, vi } from "vite-plus/test";

vi.hoisted(() => {
  vi.stubGlobal("localStorage", { getItem: () => null, setItem() {}, removeItem() {} });
});

const { default: InstallSheet } = await import("./InstallSheet");
const { default: InstalledSheet } = await import("./InstalledSheet");

function render(node: ReactNode) {
  const errors: unknown[] = [];
  try {
    renderToString(<QueryClientProvider client={new QueryClient()}>{node}</QueryClientProvider>);
  } catch (e) {
    errors.push(e);
  }
  return errors;
}

test("library sheets set up without errors", () => {
  expect(render(<InstallSheet app={null} open={false} />)).toEqual([]);
  expect(render(<InstalledSheet id={null} open={false} />)).toEqual([]);
});
