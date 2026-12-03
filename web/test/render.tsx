import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act as reactAct, createContext, use, type ReactNode } from "react";
import { createRoot } from "react-dom/client";
import { page, utils, type Locator, type LocatorSelectors } from "vite-plus/test/browser";
import { TooltipProvider } from "@/components/ui/tooltip";
import "@/i18n";
import "@/style.css";

declare global {
  var IS_REACT_ACT_ENVIRONMENT: boolean | undefined;
}

export async function act<T>(callback: () => T | Promise<T>): Promise<T> {
  const previous = globalThis.IS_REACT_ACT_ENVIRONMENT;
  globalThis.IS_REACT_ACT_ENVIRONMENT = true;
  try {
    return await reactAct(async () => await callback());
  } finally {
    globalThis.IS_REACT_ACT_ENVIRONMENT = previous;
  }
}

export interface Screen extends LocatorSelectors, AsyncDisposable {
  readonly container: HTMLElement;
  readonly locator: Locator;
  readonly rerender: (ui: ReactNode) => Promise<void>;
  readonly client: QueryClient;
}

const Ui = createContext<ReactNode>(null);

function UiOutlet() {
  return use(Ui);
}

let screens = 0;

export async function render(ui: ReactNode, { path = "/" }: { path?: string } = {}) {
  const container = document.createElement("div");
  container.id = `screen-${++screens}`;
  document.body.append(container);
  const root = createRoot(container);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createRouter({
    routeTree: createRootRoute({ component: UiOutlet }),
    history: createMemoryHistory({ initialEntries: [path] }),
    disableGlobalCatchBoundary: true,
  });
  const tree = (
    <QueryClientProvider client={client}>
      <TooltipProvider>
        <RouterProvider router={router} />
      </TooltipProvider>
    </QueryClientProvider>
  );
  const screen: Screen = {
    ...utils.getElementLocatorSelectors(document.body),
    container,
    client,
    locator: page.elementLocator(container),
    rerender: (next) => act(() => root.render(<Ui value={next}>{tree}</Ui>)),
    async [Symbol.asyncDispose]() {
      try {
        await act(() => root.unmount());
      } finally {
        container.remove();
        client.clear();
      }
    },
  };
  try {
    await screen.rerender(ui);
  } catch (error) {
    await screen[Symbol.asyncDispose]();
    throw error;
  }
  return screen;
}

export function theme(mode: "light" | "dark"): Disposable {
  const root = document.documentElement;
  const was = root.classList.contains("dark");
  root.classList.toggle("dark", mode === "dark");
  return { [Symbol.dispose]: () => void root.classList.toggle("dark", was) };
}
