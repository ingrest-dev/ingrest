import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { Fragment, useState } from "react";
import { cn } from "@/lib/utils";
import { ChevronRight, FileCode2, Folder } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { getConfigVersion, listConfigVersions } from "@/api/gen";
import CodeView from "@/components/CodeView";
import { Skeleton } from "@/components/ui/skeleton";
import { formatRelative } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import { RowButton } from "@/components/kit/row-button";

type Node = { name: string; path: string; dirs: Node[]; files: string[] };

function buildTree(files: string[]): Node {
  const root: Node = { name: "", path: "", dirs: [], files: [] };
  for (const f of files) {
    let node = root;
    const parts = f.split("/");
    for (const part of parts.slice(0, -1)) {
      const path = node.path ? `${node.path}/${part}` : part;
      let next = node.dirs.find((d) => d.path === path);
      if (!next) {
        next = { name: part, path, dirs: [], files: [] };
        node.dirs.push(next);
      }
      node = next;
    }
    node.files.push(f);
  }
  return root;
}

function firstFile(node: Node): string | undefined {
  return node.files[0] ?? node.dirs.map(firstFile).find(Boolean);
}

function ancestors(file: string): string[] {
  const parts = file.split("/").slice(0, -1);
  return parts.map((_, i) => parts.slice(0, i + 1).join("/"));
}

const rowClass = (active: boolean) =>
  cn([
    "flex items-center gap-2 truncate rounded-md py-1.5 pr-2 text-left font-mono text-xs",
    active
      ? "bg-muted text-foreground"
      : "text-muted-foreground hover:bg-muted/60 hover:text-foreground",
  ]);

function TreeRows({
  node,
  depth,
  selected,
  open,
  onSelect,
  onToggle,
}: {
  node: Node;
  depth: number;
  selected: string;
  open: Set<string>;
  onSelect: (f: string) => void;
  onToggle: (dir: string) => void;
}) {
  const pad = { paddingLeft: `${0.5 + depth * 0.875}rem` };
  return (
    <>
      {node.dirs.map((d) => (
        <Fragment key={d.path}>
          <RowButton
            aria-expanded={open.has(d.path)}
            onClick={() => {
              onToggle(d.path);
            }}
            className={rowClass(false)}
            style={pad}
          >
            <ChevronRight
              className={cn(
                "size-3.5 shrink-0 transition-transform",
                open.has(d.path) && "rotate-90",
              )}
            />
            <Folder className="size-3.5 shrink-0" />
            <span className="truncate">{d.name}</span>
          </RowButton>
          {open.has(d.path) && (
            <TreeRows
              node={d}
              depth={depth + 1}
              selected={selected}
              open={open}
              onSelect={onSelect}
              onToggle={onToggle}
            />
          )}
        </Fragment>
      ))}
      {node.files.map((f) => (
        <RowButton
          key={f}
          aria-current={selected === f ? "true" : undefined}
          onClick={() => {
            onSelect(f);
          }}
          className={rowClass(selected === f)}
          style={pad}
        >
          <FileCode2 className="size-3.5 shrink-0" />
          <span className="truncate">{f.split("/").pop()}</span>
        </RowButton>
      ))}
    </>
  );
}

type Props = Record<string, never>;
export default function WebServerFiles(_props: Props) {
  const { t } = useTranslation();
  const current = useQuery({
    queryKey: ["config-versions", "current"],
    queryFn: async () =>
      (
        await listConfigVersions({
          query: {
            limit: 20,
          },
        })
      ).data.items.find((v) => v.current) ?? null,
  });
  const version = useQuery({
    queryKey: ["config-versions", "detail", current.data?.id],
    queryFn: async () =>
      (
        await getConfigVersion({
          path: {
            id: current.data!.id,
          },
        })
      ).data,
    enabled: !!current.data,
  });
  const files = Object.keys(version.data?.files ?? {})
    .filter((f) => f !== "edge.conf" && f !== "lua.hash")
    .sort((a, b) => a.localeCompare(b));
  const tree = buildTree(files);
  const [picked, setSelected] = useState("");
  const selected = files.includes(picked) ? picked : (firstFile(tree) ?? "");
  const [opened, setOpened] = useState<Set<string> | null>(null);
  const open = opened ?? new Set(ancestors(selected));
  return current.isPending || (version.isPending && !!current.data) ? (
    <Skeleton className="h-96 rounded-lg" />
  ) : current.isError || version.isError ? (
    <p className="text-destructive text-sm">{describeError(current.error ?? version.error)}</p>
  ) : !current.data ? (
    <EmptyRow>{t("webserver.noConfig")}</EmptyRow>
  ) : (
    <div className="grid items-start gap-4 lg:grid-cols-[240px_minmax(0,1fr)]">
      <nav className="flex flex-col gap-0.5">
        <p className="wrap-anywhere text-muted-foreground mb-1 px-2 text-sm">
          {t("webserver.versionInfo", {
            message: current.data.message,
            when: formatRelative(current.data.created_at),
          })}
        </p>
        <TreeRows
          node={tree}
          depth={0}
          selected={selected}
          open={open}
          onSelect={setSelected}
          onToggle={(dir) => {
            const next = new Set(open);
            if (next.has(dir)) next.delete(dir);
            else next.add(dir);
            setOpened(next);
          }}
        />
      </nav>
      <CodeView text={version.data?.files[selected] ?? ""} title={selected} maxHeight="70vh" />
    </div>
  );
}
