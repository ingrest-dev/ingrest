import {
  Link,
  useParams,
  useRouter as useTanRouter,
  useRouterState,
  type RouterState,
} from "@tanstack/react-router";
import type { AnchorHTMLAttributes, ReactNode } from "react";

type Query = Record<string, string | undefined>;

interface Location {
  path?: string;
  query?: Query;
  hash?: string;
  replace?: boolean;
}

export type To = string | Location;

export interface Route {
  path: string;
  query: Record<string, string>;
  hash: string;
  params: Record<string, string>;
  fullPath: string;
}

export function parseSearch(search: string): Record<string, string> {
  return Object.fromEntries(new URLSearchParams(search.startsWith("?") ? search.slice(1) : search));
}

export function stringifySearch(query: Record<string, unknown>): string {
  const p = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v === undefined || v === null) continue;
    p.set(k, String(v));
  }
  const s = p.toString();
  return s ? `?${s}` : "";
}

function href(to: To, current?: { pathname: string }): string {
  if (typeof to === "string") return to;
  const path = to.path ?? current?.pathname ?? "/";
  const hash = to.hash ? (to.hash.startsWith("#") ? to.hash : `#${to.hash}`) : "";
  return `${path}${stringifySearch(to.query ?? {})}${hash}`;
}

export function shownLocation(s: RouterState) {
  if (s.status === "idle" || !s.resolvedLocation) return s.location;
  return s.matches.at(-1)?.pathname === s.location.pathname ? s.location : s.resolvedLocation;
}

export function useRoute(): Route {
  const location = useRouterState({ select: shownLocation });
  const params = useParams({ strict: false }) as Record<string, string>;
  const query = parseSearch(location.searchStr);
  const hash = location.hash ? `#${location.hash}` : "";
  return {
    path: location.pathname,
    query,
    hash,
    params,
    fullPath: `${location.pathname}${location.searchStr}${hash}`,
  };
}

export function useTargetPath() {
  return useRouterState({ select: (s) => s.location.pathname });
}

export function useRouter() {
  const router = useTanRouter();
  const go = (to: To, replace: boolean) => {
    const target = href(to, shownLocation(router.state));
    return router.navigate({
      href: target,
      replace: replace || (typeof to === "object" && !!to.replace),
    });
  };
  return {
    push: (to: To) => go(to, false),
    replace: (to: To) => go(to, true),
    patch: (query: Query, hash?: string) => {
      const loc = router.history.location;
      if (loc.pathname !== shownLocation(router.state).pathname) return Promise.resolve();
      return go(
        {
          path: loc.pathname,
          query: { ...parseSearch(loc.search), ...query },
          hash: hash ?? loc.hash,
        },
        true,
      );
    },
    back: () => router.history.back(),
  };
}

type LinkProps = Omit<AnchorHTMLAttributes<HTMLAnchorElement>, "href"> & {
  to: To;
  replace?: boolean;
  activeClass?: string;
  exactActiveClass?: string;
  children?: ReactNode;
};

export function RouterLink({
  to,
  replace,
  activeClass,
  exactActiveClass,
  className,
  children,
  ...rest
}: LinkProps) {
  const url = new URL(href(to), "http://x");
  const search = parseSearch(url.search);
  return (
    <Link
      to={url.pathname as never}
      search={search as never}
      hash={url.hash ? url.hash.slice(1) : undefined}
      replace={replace}
      className={className}
      activeProps={
        activeClass || exactActiveClass
          ? { className: [className, activeClass ?? exactActiveClass].filter(Boolean).join(" ") }
          : undefined
      }
      activeOptions={exactActiveClass ? { exact: true } : undefined}
      {...rest}
    >
      {children}
    </Link>
  );
}
