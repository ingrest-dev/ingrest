import { useEventListener } from "@/lib/hooks";
import { type ElementType, useState } from "react";
import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { useRouter, type To } from "@/lib/nav";
import { Dynamic } from "@/lib/dynamic";
import {
  Box,
  Calendar,
  Database,
  FolderOpen,
  GitBranch,
  KeyRound,
  Layers,
  LibraryBig,
  PanelsTopLeft,
  Plus,
  ScrollText,
  ShieldCheck,
  SquareTerminal,
  SunMoon,
} from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { primaryDomain } from "@/components/sites/site";
import { Button } from "@/components/ui/button";
import { Kbd } from "@/components/ui/kbd";
import { stackKey } from "@/components/stacks/stack";
import {
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  useCommandFilter,
} from "@/components/kit/command";
import { useTheme } from "@/composables/theme";
import { queries } from "@/queries";
import { navPages } from "./nav";
import { imageRef } from "@/components/containers/image";

type Entry = {
  key: string;
  label: string;
  sub?: string;
  kind?: string;
  icon: ElementType;
  to: To;
};
function entityText(e: Entry) {
  return `${e.label} ${e.sub ?? ""} ${e.kind ?? ""}`;
}

type Props = { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function CommandPalette({ open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const router = useRouter();
  const theme = useTheme();
  const pages = navPages();
  const [search, setSearch] = useState("");
  function setOpen(v: boolean) {
    if (!v) setSearch("");
    onOpenChange?.(v);
  }
  useEventListener(window, "keydown", (e) => {
    if (e.key?.toLowerCase() !== "k" || !(e.metaKey || e.ctrlKey)) return;
    e.preventDefault();
    if (e.repeat) return;
    setOpen(!open);
  });
  const opts = {
    enabled: open,
    retry: false,
    staleTime: 30_000,
  };
  const sites = useQuery({
    ...queries.sites(),
    ...opts,
  });
  const containers = useQuery({
    ...queries.containers(),
    ...opts,
  });
  const apps = useQuery({
    ...queries.apps(),
    ...opts,
  });
  const stacks = useQuery({
    ...queries.stacks(),
    ...opts,
  });
  const pg = useQuery({
    ...queries.postgres(),
    ...opts,
  });
  const cron = useQuery({
    ...queries.cron(),
    ...opts,
  });
  const certs = useQuery({
    ...queries.certificates(),
    ...opts,
  });
  const library = useQuery({
    ...queries.libraryInstalls(),
    ...opts,
  });
  const entities: Entry[] = [
    ...(sites.data ?? []).map((s) => ({
      key: `site:${s.id}`,
      label: primaryDomain(s),
      kind: t("nav.sites"),
      icon: PanelsTopLeft,
      to: `/sites/${s.id}`,
    })),
    ...(containers.data ?? []).map((c) => ({
      key: `ctr:${c.id}`,
      label: c.name,
      sub: imageRef(c.image),
      kind: t("nav.containers"),
      icon: Box,
      to: {
        path: "/containers",
        query: {
          c: c.id,
        },
      },
    })),
    ...(apps.data?.items ?? [])
      .filter((a) => !a.parent_id)
      .map((a) => ({
        key: `app:${a.id}`,
        label: a.name,
        kind: t("nav.deploy"),
        icon: GitBranch,
        to: {
          path: `/deploy/${a.id}`,
        },
      })),
    ...(stacks.data?.items ?? []).map((s) => ({
      key: `stack:${stackKey(s)}`,
      label: s.name,
      kind: t("nav.stacks"),
      icon: Layers,
      to: {
        path: "/stacks",
        query: {
          s: stackKey(s),
        },
      },
    })),
    ...(pg.data?.items ?? []).map((i) => ({
      key: `pg:${i.id}`,
      label: i.name,
      kind: "PostgreSQL",
      icon: Database,
      to: `/database/${i.id}`,
    })),
    ...(cron.data?.items ?? []).map((j) => ({
      key: `cron:${j.id}`,
      label: j.name,
      kind: "Cron",
      icon: Calendar,
      to: {
        path: "/cron",
        query: {
          job: j.id,
        },
      },
    })),
    ...(certs.data ?? []).map((c) => ({
      key: `cert:${c.id}`,
      label: c.name,
      sub: c.subjects.join(" "),
      kind: t("nav.certificates"),
      icon: ShieldCheck,
      to: {
        path: "/certificates",
        query: {
          id: c.id,
        },
      },
    })),
    ...(library.data ?? []).map((i) => ({
      key: `lib:${i.id}`,
      label: i.name,
      kind: t("nav.library"),
      icon: LibraryBig,
      to: {
        path: "/library",
        query: {
          i: i.id,
        },
      },
    })),
  ];
  const matches = useCommandFilter(search);
  const shownEntities = search.trim()
    ? entities.filter((e) => matches(entityText(e))).slice(0, 12)
    : [];
  const actions: Entry[] = (() => {
    const q = search.trim();
    const list: Entry[] = [
      {
        key: "new-site",
        label: t("shell.act.newSite"),
        icon: Plus,
        to: {
          path: "/sites",
          query: {
            new: "1",
          },
        },
      },
      {
        key: "new-container",
        label: t("shell.act.newContainer"),
        icon: Plus,
        to: {
          path: "/containers",
          query: {
            create: "",
          },
        },
      },
      {
        key: "new-app",
        label: t("shell.act.newApp"),
        icon: Plus,
        to: {
          path: "/deploy",
          query: {
            new: "1",
          },
        },
      },
      {
        key: "new-cron",
        label: t("shell.act.newCron"),
        icon: Plus,
        to: {
          path: "/cron",
          query: {
            new: "1",
          },
        },
      },
      {
        key: "new-token",
        label: t("shell.act.newToken"),
        icon: KeyRound,
        to: {
          path: "/tokens",
          query: {
            new: "1",
          },
        },
      },
      {
        key: "terminal",
        label: t("shell.act.terminal"),
        icon: SquareTerminal,
        to: "/terminal",
      },
    ];
    if (q) {
      list.unshift({
        key: "logs",
        label: t("shell.act.searchLogs", {
          q,
        }),
        icon: ScrollText,
        to: {
          path: "/logs",
          query: {
            q,
          },
        },
      });
      if (q.startsWith("/"))
        list.unshift({
          key: "files",
          label: t("shell.act.openPath", {
            q,
          }),
          icon: FolderOpen,
          to: {
            path: "/files",
            query: {
              path: q,
            },
          },
        });
    }
    return list;
  })();
  function run(fn: () => unknown) {
    setOpen(false);
    fn();
  }
  return (
    <CommandDialog
      open={open}
      onOpenChange={setOpen}
      title={t("shell.palette")}
      description={t("shell.paletteHint")}
    >
      <CommandInput placeholder={t("shell.paletteSearch")} value={search} onValueChange={setSearch}>
        <Button
          variant="outline"
          size="xs"
          onClick={() => {
            setOpen(false);
          }}
        >
          esc
        </Button>
      </CommandInput>
      <CommandList>
        <CommandEmpty className="text-muted-foreground text-xs">
          {t("shell.nothingFound")}
        </CommandEmpty>
        {shownEntities.length > 0 && (
          <CommandGroup heading={t("shell.found")}>
            {shownEntities.map((e) => (
              <CommandItem
                key={e.key}
                value={`${e.key} ${entityText(e)}`}
                onSelect={() => {
                  run(() => router.push(e.to));
                }}
              >
                <Dynamic is={e.icon} />
                <span className="truncate">{e.label}</span>
                {e.sub && <span className="text-muted-foreground min-w-0 truncate">{e.sub}</span>}
                <span className="text-muted-foreground ml-auto shrink-0 text-xs">{e.kind}</span>
              </CommandItem>
            ))}
          </CommandGroup>
        )}
        <CommandGroup heading={t("shell.actions")}>
          {actions.map((a) => (
            <CommandItem
              key={a.key}
              value={`${a.key} ${a.label}`}
              onSelect={() => {
                run(() => router.push(a.to));
              }}
            >
              <Dynamic is={a.icon} />
              {a.label}
            </CommandItem>
          ))}
          <CommandItem
            value={t("shell.toggleTheme")}
            onSelect={() => {
              run(theme.toggle);
            }}
          >
            <SunMoon />
            {t("shell.toggleTheme")}
          </CommandItem>
        </CommandGroup>
        <CommandGroup heading={t("shell.pages")}>
          {pages.map((p) => (
            <CommandItem
              key={p.to}
              value={`${tx(p.label)} ${p.keywords ? tx(p.keywords) : ""}`}
              onSelect={() => {
                run(() => router.push(p.to));
              }}
            >
              <Dynamic is={p.icon} />
              {tx(p.label)}
            </CommandItem>
          ))}
        </CommandGroup>
      </CommandList>
      <div className="text-muted-foreground hidden items-center gap-4 border-t px-4 py-2.5 text-xs sm:flex">
        <span className="flex items-center gap-1.5">
          <Kbd>↑↓</Kbd>
          {t("shell.paletteMove")}
        </span>
        <span className="flex items-center gap-1.5">
          <Kbd>↵</Kbd>
          {t("shell.paletteOpen")}
        </span>
      </div>
    </CommandDialog>
  );
}
