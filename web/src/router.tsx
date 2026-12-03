import {
  createRootRoute,
  createRoute,
  createRouter,
  lazyRouteComponent,
  Outlet,
  redirect,
  useParams,
  type AnyRoute,
  type RouteComponent,
} from "@tanstack/react-router";
import { useEffect } from "react";
import { dnsHashes } from "@/components/outbound/outbound";
import {
  hold,
  isStaleChunk,
  reloadStaleChunk,
  settle,
  startNavigation,
} from "@/composables/navigation";
import RouteErrorView from "@/components/RouteErrorView";
import { reportCrash, setCrashRoute } from "@/composables/crash";
import { isNetworkError } from "@/api/http";
import { parseSearch, stringifySearch } from "@/lib/nav";
import {
  legacyPostgresHref,
  pages,
  publicPages,
  redirectHref,
  redirects,
  type PageRoute,
} from "@/routes";
import { refreshSession, session, updateSession } from "@/session";
import App from "@/App";

declare module "@tanstack/react-router" {
  interface StaticDataRouteOption {
    title?: string;
    parent?: { title: string; to: string };
    bleed?: boolean;
  }
  interface Register {
    router: typeof router;
  }
}

type Module = { default: RouteComponent };

const modules = import.meta.glob<Module>(["./pages/*.tsx", "./layouts/*.tsx", "!./**/*.test.tsx"]);

function lazyPage(file: string) {
  const loader = modules[file];
  if (!loader) throw new Error(`missing ${file}`);
  const Lazy = lazyRouteComponent(loader);
  const Page = () => <Lazy {...(useParams({ strict: false }) as Record<string, string>)} />;
  Page.preload = Lazy.preload;
  return Page;
}

function hashOf(hash: string) {
  return hash ? `#${hash}` : "";
}

const rootRoute = createRootRoute({
  component: App,
  beforeLoad: async ({ location }) => {
    if (!session().loaded) {
      try {
        await refreshSession();
      } catch {
        updateSession({ unreachable: true });
        return;
      }
    }
    const s = session();
    const path = location.pathname;
    if (s.setupRequired) {
      if (path !== "/setup") throw redirect({ href: `/setup${hashOf(location.hash)}` });
      return;
    }
    if (path === "/setup") throw redirect({ href: s.authenticated ? "/" : "/login" });
    if (!s.authenticated && !publicPages.includes(path) && path !== "/oauth/consent") {
      const full = `${location.pathname}${location.searchStr}${hashOf(location.hash)}`;
      throw redirect({ href: full !== "/" ? `/login?next=${encodeURIComponent(full)}` : "/login" });
    }
    if (!s.authenticated && path === "/oauth/consent") {
      const full = `${location.pathname}${location.searchStr}`;
      throw redirect({ href: `/login?next=${encodeURIComponent(full)}` });
    }
    if (s.authenticated && path === "/login") throw redirect({ href: "/" });
  },
});

const setupRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/setup",
  component: lazyPage("./pages/SetupPage.tsx"),
});

const loginRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/login",
  component: lazyPage("./pages/LoginPage.tsx"),
});

const consentRoute = createRoute({
  getParentRoute: () => rootRoute,
  path: "/oauth/consent",
  component: lazyPage("./pages/OAuthConsentPage.tsx"),
});

const appRoute = createRoute({
  getParentRoute: () => rootRoute,
  id: "app",
  component: lazyPage("./layouts/AppLayout.tsx"),
});

function pageRoute(p: PageRoute): AnyRoute {
  return createRoute({
    getParentRoute: () => appRoute,
    path: p.path,
    component: lazyPage(`./pages/${p.page}.tsx`),
    staticData: { title: p.title, parent: p.parent, bleed: p.bleed },
    loader: p.load ? ({ params }) => hold(p.load!(params as Record<string, string>)) : undefined,
    beforeLoad:
      p.path === "/outbound"
        ? ({ location }) => {
            if (dnsHashes.includes(hashOf(location.hash)))
              throw redirect({ href: `/dns${location.searchStr}${hashOf(location.hash)}` });
          }
        : undefined,
  });
}

const redirectRoutes = redirects.map((r) =>
  createRoute({
    getParentRoute: () => appRoute,
    path: r.path,
    beforeLoad: ({ location }) => {
      throw redirect({ href: redirectHref(r, location.hash) });
    },
  }),
);

const vulnSettings = createRoute({
  getParentRoute: () => appRoute,
  path: "/vulns/settings",
  beforeLoad: ({ location }) => {
    throw redirect({ href: `/vulns${stringifySearch({ settings: location.hash || "sources" })}` });
  },
});

const legacyPostgres = createRoute({
  getParentRoute: () => appRoute,
  path: "/postgres",
  beforeLoad: ({ location }) => {
    throw redirect({ href: legacyPostgresHref(location.searchStr, location.hash) });
  },
});

const notFound = createRoute({
  getParentRoute: () => appRoute,
  path: "$",
  component: lazyPage("./pages/NotFoundPage.tsx"),
});

const routeTree = rootRoute.addChildren([
  setupRoute,
  loginRoute,
  consentRoute,
  appRoute.addChildren([
    ...pages.map(pageRoute),
    ...redirectRoutes,
    vulnSettings,
    legacyPostgres,
    notFound,
  ]),
]);

function RouteError({ error, reset }: { error: unknown; reset: () => void }) {
  const stale = isStaleChunk(error);
  useEffect(() => {
    if (reloadStaleChunk(error, location.pathname + location.search + location.hash)) return;
    if (isNetworkError(error)) updateSession({ unreachable: true });
    else reportCrash(error);
  }, [error]);
  if (stale || isNetworkError(error)) return null;
  return (
    <RouteErrorView
      error={error}
      reset={() => {
        reset();
        void router.invalidate();
      }}
    />
  );
}
export const router = createRouter({
  routeTree,
  parseSearch,
  stringifySearch,
  defaultPreload: "intent",
  defaultPreloadStaleTime: 0,
  defaultPendingMs: 1000,
  defaultErrorComponent: RouteError,
  scrollRestoration: true,
});

setCrashRoute(() => router.state.matches.at(-1)?.fullPath ?? location.pathname);

router.subscribe("onBeforeNavigate", ({ fromLocation, toLocation }) => {
  if (fromLocation?.pathname !== toLocation.pathname) {
    startNavigation();
  }
});

router.subscribe("onResolved", () => {
  settle();
});

export { Outlet };
