import EmptyRow from "@/components/EmptyRow";
import { DisabledHint } from "@/components/kit/disabled-hint";
import { TextButton } from "@/components/kit/text-button";
import { Fragment, useRef, useState, type DragEvent, type ElementType } from "react";
import { useTranslation } from "react-i18next";
import { tx } from "@/i18n";
import { useRoute, useRouter } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { localStore, useStore } from "@/lib/store";
import { Dynamic } from "@/lib/dynamic";
import { Badge } from "@/components/kit/badge";
import {
  Archive,
  ArrowUp,
  Calculator,
  CircleAlert,
  Copy,
  Download,
  Ellipsis,
  FilePlus,
  Folder,
  FolderInput,
  FolderOpen,
  FolderPlus,
  FolderUp,
  KeyRound,
  Lock,
  PanelLeftClose,
  PanelLeftOpen,
  MapPin,
  PackageOpen,
  Pencil,
  RefreshCw,
  Search,
  ShieldAlert,
  SquareTerminal,
  Trash2,
  Upload,
  X,
} from "lucide-react";
import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createDirectory,
  copyFile,
  deleteFiles,
  extractArchive,
  computeDirUsage,
  getFilePlaces,
  listFiles,
  moveFile,
  searchFiles,
  writeFile,
  type FileEntry,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import FilePager, {
  lastPage,
  storePageSize,
  storedPageSize,
  type PageSize,
} from "@/components/files/FilePager";
import { useDebounced } from "@/lib/hooks";
import ArchiveDialog from "@/components/files/ArchiveDialog";
import FileEditor from "@/components/files/FileEditor";
import PathDialog from "@/components/files/PathDialog";
import PermDialog from "@/components/files/PermDialog";
import TrashView from "@/components/files/TrashView";
import UploadPanel from "@/components/files/UploadPanel";
import {
  baseName,
  fileIcon,
  formatSize,
  isArchive,
  isDirLike,
  joinPath,
  parentPath,
  placeIcons,
  type Zone,
} from "@/components/files/files";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@/components/ui/context-menu";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/kit/dropdown-menu";
import { Label } from "@/components/ui/label";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyAction, notifyError, notifySuccess } from "@/composables/feedback";
import { requestSudo, withSudo } from "@/composables/sudo";
import { droppedFiles, useUploads } from "@/composables/uploads";
import { session } from "@/session";
import { useHeldQuery } from "@/composables/navigation";
import { currentNode, withNode } from "@/composables/node";
import { RowButton } from "@/components/kit/row-button";
import SearchInput from "@/components/SearchInput";

type DialogKind = "mkdir" | "touch" | "rename" | "copy" | "move" | "extract";
interface MenuAction {
  key: string;
  icon: ElementType;
  label: string;
  run: () => void;
  sep?: boolean;
  destructive?: boolean;
}
const placesPanel = localStore(
  "ingrest.files.places",
  "open",
  (v): v is "open" | "closed" => v === "open" || v === "closed",
);

export default function FilesPage() {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const qc = useQueryClient();
  const up = useUploads();
  const places = useQuery({
    queryKey: ["files", "places"],
    queryFn: async () => (await getFilePlaces()).data.items,
    staleTime: 60_000,
  });
  const trashView = route.query.view === "trash";
  const path = (() => {
    const q = route.query.path;
    if (typeof q === "string" && q.startsWith("/")) return q;
    return places.data?.find((p) => p.id === "sites" && p.exists)?.path ?? "/";
  })();
  const opened = typeof route.query.open === "string" ? route.query.open : "";
  function go(p: string) {
    void router.push({
      query: {
        path: p,
      },
    });
  }
  function openFile(p: string) {
    void router.patch({ open: p });
  }
  function closeFile() {
    void router.patch({ open: undefined });
  }
  const [q, setQ] = useState("");
  const [deep, setDeep] = useState(false);
  const [page, setPage] = useState(0);
  const [pageSize, setPageSize] = useState<PageSize>(storedPageSize);
  const shallowQ = useDebounced(deep ? "" : q.trim(), 250);
  const listing = useQuery({
    queryKey: ["files", "list", path, shallowQ, page, pageSize],
    queryFn: async () =>
      (
        await listFiles({
          query: {
            path: path,
            q: shallowQ || undefined,
            offset: page * pageSize,
            limit: pageSize,
          },
        })
      ).data,
    enabled: !trashView && (!!route.query.path || places.isSuccess),
    retry: false,
    placeholderData: keepPreviousData,
  });
  const held = useHeldQuery(listing.isPlaceholderData);
  const zone: Zone = listing.data?.zone ?? "sudo";
  const writable = zone === "free" || zone === "sudo";
  const [selected, setSelected] = useState(new Set<string>());
  const [seenPath, setSeenPath] = useState(path);
  if (seenPath !== path) {
    setSeenPath(path);
    setQ("");
    setDeep(false);
    setPage(0);
    setSelected(new Set());
  }
  const [seenQ, setSeenQ] = useState(shallowQ);
  if (seenQ !== shallowQ) {
    setSeenQ(shallowQ);
    setPage(0);
    setSelected(new Set());
  }
  const total = listing.data?.total ?? 0;
  if (listing.data && page > lastPage(total, pageSize)) setPage(lastPage(total, pageSize));
  function turnPage(next: number) {
    setPage(next);
    setSelected(new Set());
  }
  function resize(size: PageSize) {
    storePageSize(size);
    setPageSize(size);
    setPage(0);
    setSelected(new Set());
  }
  const [sizing, setSizing] = useState(new Set<string>());
  async function measure(paths: string[]) {
    if (!paths.length) return;
    setSizing((prev) => new Set([...prev, ...paths]));
    try {
      await computeDirUsage({ body: { paths } });
      await qc.invalidateQueries({ queryKey: ["files", "list", path] });
    } catch (err) {
      notifyError(err);
    } finally {
      setSizing((prev) => new Set([...prev].filter((p) => !paths.includes(p))));
    }
  }
  const search = useQuery({
    queryKey: ["files", "search", path, q.trim()],
    queryFn: async () =>
      (
        await searchFiles({
          query: {
            path: path,
            q: q.trim(),
            limit: 300,
          },
        })
      ).data,
    enabled: deep && q.trim().length > 0,
    retry: false,
  });
  const entries: FileEntry[] = (() => {
    if (deep && q.trim()) return search.data?.items ?? [];
    return held.expired ? [] : (listing.data?.entries ?? []);
  })();
  const busyList = deep && q.trim() ? search.isFetching : listing.isPending || held.expired;
  const totalSize = entries.filter((e) => e.type === "file").reduce((n, e) => n + e.size, 0);
  const crumbs = (() => {
    const parts = path.split("/").filter(Boolean);
    return [
      {
        label: "/",
        path: "/",
      },
      ...parts.map((p, i) => ({
        label: p,
        path: `/${parts.slice(0, i + 1).join("/")}`,
      })),
    ];
  })();
  const selection = entries.filter((e) => selected.has(e.path));
  const allSelected = entries.length > 0 && entries.every((e) => selected.has(e.path));
  function toggle(e: FileEntry, on: boolean) {
    const s = new Set(selected);
    if (on) s.add(e.path);
    else s.delete(e.path);
    setSelected(s);
  }
  function toggleAll(on: boolean) {
    setSelected(on ? new Set(entries.map((e) => e.path)) : new Set());
  }
  function activate(e: FileEntry) {
    if (isDirLike(e)) {
      go(e.path);
      return;
    }
    openFile(e.path);
  }
  function tagLabel(tag?: string) {
    return tag ? tx(`files.tags.${tag}`) : "";
  }
  const banner = (() => {
    if (trashView || !listing.data) return null;
    if (zone === "protected")
      return {
        icon: Lock,
        text: t("files.zone.protected"),
        tone: "warning",
      };
    if (zone === "readonly")
      return {
        icon: Lock,
        text: t("files.zone.readonly"),
        tone: "warning",
      };
    if (zone === "sudo")
      return {
        icon: ShieldAlert,
        text: t("files.zone.sudo"),
        tone: "muted",
      };
    return null;
  })();
  const refresh = () =>
    qc.invalidateQueries({
      queryKey: ["files"],
    });
  function inSudo() {
    return session().sudoUntil > Date.now();
  }
  function readNeedsSudo(p: string) {
    const name = p.split("/").pop() ?? "";
    if (name === ".env" || name.startsWith(".env.")) return true;
    if (zone === "readonly")
      return ["/proc", "/sys", "/dev"].some((r) => p === r || p.startsWith(r + "/"));
    return zone !== "free";
  }
  async function download(p: string) {
    try {
      if (readNeedsSudo(p) && !inSudo()) await requestSudo();
      const a = document.createElement("a");
      a.href = withNode(`/api/v1/files/download?path=${encodeURIComponent(p)}`);
      a.rel = "noopener";
      document.body.appendChild(a);
      a.click();
      a.remove();
    } catch (err) {
      notifyError(err);
    }
  }
  const [dialog, setDialog] = useState<{
    kind: DialogKind;
    entry?: FileEntry;
  }>();
  const [dialogOpen, setDialogOpen] = useState(false);
  const [dialogBusy, setDialogBusy] = useState(false);
  const [dialogError, setDialogError] = useState("");
  const [extractOverwrite, setExtractOverwrite] = useState(false);
  function openDialog(kind: DialogKind, entry?: FileEntry) {
    setDialog({
      kind,
      entry,
    });
    setDialogError("");
    setExtractOverwrite(false);
    setDialogOpen(true);
  }
  const dialogProps = (() => {
    const d = dialog;
    if (!d)
      return {
        title: "",
        label: "",
        initial: "",
        action: "",
      };
    const e = d.entry;
    switch (d.kind) {
      case "mkdir":
        return {
          title: t("files.dialogs.mkdir"),
          label: t("files.dialogs.name"),
          initial: "",
          action: t("common.create"),
          mono: true,
        };
      case "touch":
        return {
          title: t("files.dialogs.touch"),
          label: t("files.dialogs.name"),
          initial: "",
          action: t("common.create"),
          mono: true,
        };
      case "rename":
        return {
          title: t("files.dialogs.rename"),
          label: t("files.dialogs.name"),
          initial: e?.name ?? "",
          action: t("files.actions.rename"),
          select: "name" as const,
        };
      case "copy":
        return {
          title: t("files.dialogs.copy", {
            name: e?.name ?? "",
          }),
          label: t("files.dialogs.target"),
          initial: e?.path ?? "",
          action: t("files.actions.copy"),
          hint: t("files.dialogs.targetHint"),
        };
      case "move":
        return {
          title: t("files.dialogs.move", {
            name: e?.name ?? "",
          }),
          label: t("files.dialogs.target"),
          initial: e?.path ?? "",
          action: t("files.actions.move"),
          hint: t("files.dialogs.targetHint"),
        };
      case "extract":
        return {
          title: t("files.dialogs.extract", {
            name: e?.name ?? "",
          }),
          label: t("files.dialogs.extractTo"),
          initial: joinPath(
            path,
            (e?.name ?? "").replace(/\.(zip|tar|tar\.gz|tgz|tar\.zst|tzst)$/i, ""),
          ),
          action: t("files.actions.extract"),
        };
    }
    return {
      title: "",
      label: "",
      initial: "",
      action: "",
    };
  })();
  function jobStarted(id: string, message: string) {
    notifyAction(message, {
      label: t("files.openJob"),
      onClick: () => void router.push(`/jobs/${id}`),
    });
  }
  async function submitDialog(value: string) {
    const d = dialog;
    if (!d) return;
    setDialogBusy(true);
    setDialogError("");
    const e = d.entry;
    try {
      switch (d.kind) {
        case "mkdir":
          await withSudo(() =>
            createDirectory({
              body: {
                path: joinPath(path, value),
              },
            }),
          );
          break;
        case "touch": {
          const p = joinPath(path, value);
          await withSudo(() =>
            writeFile({
              body: {
                path: p,
                content: "",
                create: true,
              },
            }),
          );
          openFile(p);
          break;
        }
        case "rename":
          await withSudo(() =>
            moveFile({
              body: {
                from: e!.path,
                to: joinPath(parentPath(e!.path), value),
              },
            }),
          );
          if (opened === e!.path) closeFile();
          break;
        case "copy":
          await withSudo(() =>
            copyFile({
              body: {
                from: e!.path,
                to: value,
              },
            }),
          );
          notifySuccess(
            t("files.copied", {
              path: value,
            }),
          );
          break;
        case "move":
          await withSudo(() =>
            moveFile({
              body: {
                from: e!.path,
                to: value,
              },
            }),
          );
          if (opened === e!.path) closeFile();
          notifySuccess(
            t("files.moved", {
              path: value,
            }),
          );
          break;
        case "extract": {
          const { data } = await withSudo(() =>
            extractArchive({
              body: {
                path: e!.path,
                dest: value,
                overwrite: extractOverwrite,
              },
            }),
          );
          jobStarted(data.job_id, t("files.extracting"));
          break;
        }
      }
      setDialogOpen(false);
      void refresh();
    } catch (err) {
      setDialogError(describeError(err));
    } finally {
      setDialogBusy(false);
    }
  }
  const [removeList, setRemoveList] = useState<FileEntry[]>([]);
  const [removeOpen, setRemoveOpen] = useState(false);
  const [removeBusy, setRemoveBusy] = useState(false);
  const [removeError, setRemoveError] = useState("");
  const [permanent, setPermanent] = useState(false);
  function askRemove(list: FileEntry[]) {
    setRemoveList(list);
    setPermanent(false);
    setRemoveError("");
    setRemoveOpen(true);
  }
  async function remove() {
    setRemoveBusy(true);
    setRemoveError("");
    try {
      const paths = removeList.map((e) => e.path);
      await withSudo(() =>
        deleteFiles({
          body: {
            paths,
            permanent: permanent,
          },
        }),
      );
      setRemoveOpen(false);
      if (paths.includes(opened)) closeFile();
      setSelected(new Set());
      notifySuccess(
        permanent
          ? t("files.deleted", { n: paths.length })
          : t("files.trashed", { n: paths.length }),
      );
      void refresh();
    } catch (err) {
      setRemoveError(describeError(err));
    } finally {
      setRemoveBusy(false);
    }
  }
  const [permList, setPermList] = useState<FileEntry[]>([]);
  const [permOpen, setPermOpen] = useState(false);
  function askPerm(list: FileEntry[]) {
    setPermList(list);
    setPermOpen(true);
  }
  const [archiveList, setArchiveList] = useState<FileEntry[]>([]);
  const [archiveOpen, setArchiveOpen] = useState(false);
  function askArchive(list: FileEntry[]) {
    setArchiveList(list);
    setArchiveOpen(true);
  }
  function openTerminal(dir: string) {
    void router.push({
      path: "/terminal",
      query: {
        cwd: dir,
      },
    });
  }
  function entryActions(e: FileEntry): MenuAction[] {
    const out: MenuAction[] = [];
    if (isDirLike(e))
      out.push({
        key: "open",
        icon: FolderOpen,
        label: t("files.actions.open"),
        run: () => go(e.path),
      });
    else
      out.push({
        key: "edit",
        icon: Pencil,
        label: t("files.actions.edit"),
        run: () => openFile(e.path),
      });
    if (deep && q.trim())
      out.push({
        key: "reveal",
        icon: FolderOpen,
        label: t("files.actions.reveal"),
        run: () => go(parentPath(e.path)),
      });
    if (e.type === "dir" && zone !== "protected")
      out.push({
        key: "usage",
        icon: Calculator,
        label: t("files.usage.one"),
        run: () => void measure([e.path]),
      });
    if (e.type === "dir")
      out.push({
        key: "terminal",
        icon: SquareTerminal,
        label: t("files.actions.terminal"),
        run: () => openTerminal(e.path),
      });
    if (zone !== "protected" || !isDirLike(e)) {
      out.push({
        key: "download",
        icon: Download,
        label: e.type === "dir" ? t("files.actions.downloadDir") : t("files.actions.download"),
        run: () => void download(e.path),
      });
    }
    if (!writable) return out;
    out.push(
      {
        key: "rename",
        icon: Pencil,
        label: t("files.actions.rename"),
        run: () => openDialog("rename", e),
        sep: true,
      },
      {
        key: "copy",
        icon: Copy,
        label: t("files.actions.copyTo"),
        run: () => openDialog("copy", e),
      },
      {
        key: "move",
        icon: FolderInput,
        label: t("files.actions.moveTo"),
        run: () => openDialog("move", e),
      },
      {
        key: "perm",
        icon: KeyRound,
        label: t("files.actions.perm"),
        run: () => askPerm([e]),
      },
      {
        key: "archive",
        icon: Archive,
        label: t("files.actions.archive"),
        run: () => askArchive([e]),
      },
    );
    if (e.type === "file" && isArchive(e.name))
      out.push({
        key: "extract",
        icon: PackageOpen,
        label: t("files.actions.extract"),
        run: () => openDialog("extract", e),
      });
    out.push({
      key: "delete",
      icon: Trash2,
      label: t("common.delete"),
      run: () => askRemove([e]),
      sep: true,
      destructive: true,
    });
    return out;
  }
  function folderActions(): MenuAction[] {
    const out: MenuAction[] = [
      {
        key: "terminal",
        icon: SquareTerminal,
        label: t("files.actions.terminalHere"),
        run: () => openTerminal(path),
      },
    ];
    if (writable) {
      out.push(
        {
          key: "touch",
          icon: FilePlus,
          label: t("files.dialogs.touch"),
          run: () => openDialog("touch"),
          sep: true,
        },
        {
          key: "mkdir",
          icon: FolderPlus,
          label: t("files.dialogs.mkdir"),
          run: () => openDialog("mkdir"),
        },
        {
          key: "upload",
          icon: Upload,
          label: t("files.upload"),
          run: () => pickFiles(),
        },
        {
          key: "uploadFolder",
          icon: FolderUp,
          label: t("files.uploadFolder"),
          run: () => pickFolder(),
        },
      );
    }
    out.push({
      key: "refresh",
      icon: RefreshCw,
      label: t("common.refresh"),
      run: () => void refresh(),
      sep: true,
    });
    return out;
  }
  const [ctxEntry, setCtxEntry] = useState<FileEntry | null>(null);
  const ctxActions = ctxEntry ? entryActions(ctxEntry) : folderActions();
  const fileInput = useRef<HTMLInputElement | null>(null);
  function pickFiles() {
    if (writable) fileInput.current?.click();
  }
  const folderInput = useRef<HTMLInputElement | null>(null);
  function pickFolder() {
    if (writable) folderInput.current?.click();
  }
  function onPicked(input: HTMLInputElement) {
    if (input.files?.length) up.add(input.files, path);
    input.value = "";
  }
  const [dragging, setDragging] = useState(false);
  const [dropTarget, setDropTarget] = useState("");
  const dragDepth = useRef(0);
  function onDragEnter(e: DragEvent) {
    if (!writable || trashView || !e.dataTransfer?.types.includes("Files")) return;
    dragDepth.current++;
    setDragging(true);
  }
  function onDragLeave() {
    dragDepth.current = Math.max(0, dragDepth.current - 1);
    if (!dragDepth.current) {
      setDragging(false);
      setDropTarget("");
    }
  }
  function onRowDrag(e: FileEntry) {
    if (dragging) setDropTarget(e.type === "dir" ? e.path : "");
  }
  async function onDrop(e: DragEvent) {
    const dir = dropTarget || path;
    dragDepth.current = 0;
    setDragging(false);
    setDropTarget("");
    if (!e.dataTransfer || !writable) return;
    const node = currentNode.get();
    try {
      const dropped = await droppedFiles(e.dataTransfer);
      if (dropped.files.length || dropped.dirs.length) up.add(dropped, dir, node);
    } catch (err) {
      notifyError(err);
    }
  }
  const placesOpen = useStore(placesPanel) === "open";
  const placeLabel = (id: string) => tx(`files.places.${id}`, { defaultValue: id });
  const currentPlace = places.data?.find((p) => p.path === path)?.id;
  return (
    <div className="flex min-h-0 flex-1">
      <aside
        className={cn([
          "hidden w-[220px] shrink-0 flex-col gap-0.5 overflow-auto border-r px-2 py-3",
          placesOpen && "md:flex",
        ])}
      >
        <span className="text-muted-foreground px-2 pt-1 pb-1.5 text-xs font-medium">
          {t("files.quick")}
        </span>
        {places.isPending
          ? Array.from({ length: 6 }, (_, i) => i + 1).map((i) => (
              <Skeleton key={i} className="mx-2 my-1 h-6" />
            ))
          : null}
        {(places.data ?? []).map((p) => (
          <RowButton
            key={p.id}
            disabled={!p.exists}
            title={p.path}
            onClick={() => {
              go(p.path);
            }}
            className={cn([
              "flex h-8 items-center gap-2 rounded-md px-2 text-left text-xs disabled:opacity-50",
              !trashView && path === p.path ? "bg-muted font-medium" : "hover:bg-muted/60",
            ])}
          >
            <Dynamic
              is={placeIcons[p.id] ?? Folder}
              className="text-muted-foreground size-3.5 shrink-0"
            />
            <span className="min-w-0 flex-1 truncate">{placeLabel(p.id)}</span>
            {p.zone === "protected" ? <Lock className="text-muted-foreground/70 size-3" /> : null}
          </RowButton>
        ))}
        <div className="my-2 border-t" />
        <RowButton
          onClick={() => {
            void router.push({
              query: {
                view: "trash",
              },
            });
          }}
          className={cn([
            "flex h-8 items-center gap-2 rounded-md px-2 text-left text-xs",
            trashView ? "bg-muted font-medium" : "hover:bg-muted/60",
          ])}
        >
          <Trash2 className="text-muted-foreground size-3.5 shrink-0" />
          <span className="flex-1">{t("files.trash.title")}</span>
        </RowButton>
      </aside>
      {trashView ? (
        <TrashView onOpen={go} />
      ) : (
        <div
          onDragEnter={(e) => {
            e.preventDefault();
            onDragEnter(e);
          }}
          onDragOver={(e) => {
            e.preventDefault();
          }}
          onDragLeave={onDragLeave}
          onDrop={(e) => {
            e.preventDefault();
            void onDrop(e);
          }}
          className="relative flex min-w-0 flex-1 flex-col"
        >
          <div className="flex h-13 shrink-0 items-center gap-2 border-b px-3 sm:px-4">
            <DropdownMenu>
              <DropdownMenuTrigger
                render={
                  <Button
                    variant="outline"
                    size="icon"
                    aria-label={t("files.quick")}
                    className={cn(placesOpen && "md:hidden")}
                  />
                }
              >
                <MapPin />
              </DropdownMenuTrigger>
              <DropdownMenuContent align="start">
                {(places.data?.filter((x) => x.exists) ?? []).map((p) => (
                  <DropdownMenuItem
                    key={p.id}
                    onClick={() => {
                      go(p.path);
                    }}
                  >
                    <Dynamic is={placeIcons[p.id] ?? Folder} />
                    {placeLabel(p.id)}
                  </DropdownMenuItem>
                ))}
                <DropdownMenuSeparator />
                <DropdownMenuItem
                  onClick={() => {
                    void router.push({
                      query: {
                        view: "trash",
                      },
                    });
                  }}
                >
                  <Trash2 />
                  {t("files.trash.title")}
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
            <Button
              variant="ghost"
              size="icon"
              aria-label={placesOpen ? t("files.hidePlaces") : t("files.showPlaces")}
              aria-pressed={placesOpen}
              onClick={() => {
                placesPanel.set(placesOpen ? "closed" : "open");
              }}
              className="hidden shrink-0 md:inline-flex"
            >
              {placesOpen ? <PanelLeftClose /> : <PanelLeftOpen />}
            </Button>
            <Button
              variant="outline"
              size="icon"
              disabled={path === "/"}
              aria-label={t("files.up")}
              onClick={() => {
                go(parentPath(path));
              }}
              className="shrink-0"
            >
              <ArrowUp />
            </Button>
            <nav
              aria-label={t("files.path")}
              className="flex min-w-0 flex-1 items-center overflow-x-auto font-mono text-xs whitespace-nowrap"
            >
              {crumbs.map((c, i) => (
                <Fragment key={c.path}>
                  <RowButton
                    onClick={() => {
                      go(c.path);
                    }}
                    className={cn([
                      "h-7 shrink-0 rounded-sm px-1.5",
                      i === crumbs.length - 1
                        ? "text-foreground"
                        : "text-muted-foreground hover:bg-muted",
                    ])}
                  >
                    {c.label}
                  </RowButton>
                  {i > 0 && i < crumbs.length - 1 ? (
                    <span className="text-muted-foreground/70">/</span>
                  ) : null}
                </Fragment>
              ))}
            </nav>
            <SearchInput
              className="hidden w-[200px] min-w-[100px] shrink sm:flex"
              value={q}
              onValueChange={setQ}
              placeholder={t("files.filter")}
              onKeyDown={(e) => {
                if (e.key === "Enter") setDeep(!!q.trim());
                else if (e.key === "Escape") {
                  setQ("");
                  setDeep(false);
                }
              }}
            />
            <Button
              variant="outline"
              size="icon"
              title={t("files.usage.all")}
              aria-label={t("files.usage.all")}
              disabled={
                zone === "protected" || sizing.size > 0 || !entries.some((e) => e.type === "dir")
              }
              onClick={() =>
                void measure(entries.filter((e) => e.type === "dir").map((e) => e.path))
              }
              className="shrink-0"
            >
              <Calculator />
            </Button>
            <Button
              variant="outline"
              size="icon"
              title={t("files.actions.terminalHere")}
              onClick={() => {
                openTerminal(path);
              }}
              className="shrink-0"
            >
              <SquareTerminal />
            </Button>
            <DisabledHint reason={writable ? undefined : banner?.text}>
              <Button
                variant="outline"
                size="icon"
                disabled={!writable}
                title={t("files.dialogs.touch")}
                onClick={() => {
                  openDialog("touch");
                }}
                className="shrink-0"
              >
                <FilePlus />
              </Button>
            </DisabledHint>
            <DisabledHint reason={writable ? undefined : banner?.text}>
              <Button
                variant="outline"
                size="icon"
                disabled={!writable}
                title={t("files.dialogs.mkdir")}
                onClick={() => {
                  openDialog("mkdir");
                }}
                className="shrink-0"
              >
                <FolderPlus />
              </Button>
            </DisabledHint>
            <DisabledHint reason={writable ? undefined : banner?.text}>
              <Button
                disabled={!writable}
                aria-label={t("files.upload")}
                onClick={pickFiles}
                className="shrink-0"
              >
                <Upload />
                <span className="hidden sm:inline">{t("files.upload")}</span>
              </Button>
            </DisabledHint>
            <DisabledHint reason={writable ? undefined : banner?.text}>
              <Button
                variant="outline"
                size="icon"
                disabled={!writable}
                title={t("files.uploadFolder")}
                onClick={pickFolder}
                className="shrink-0"
              >
                <FolderUp />
              </Button>
            </DisabledHint>
            <input
              ref={fileInput}
              type="file"
              multiple
              onChange={(e) => onPicked(e.target)}
              className="hidden"
            />
            <input
              ref={folderInput}
              type="file"
              {...{ webkitdirectory: "" }}
              onChange={(e) => onPicked(e.target)}
              className="hidden"
            />
          </div>
          {banner ? (
            <div
              className={cn([
                "flex items-start gap-2 border-b px-4 py-2 text-sm",
                banner.tone === "warning"
                  ? "bg-warning-bg border-warning-border text-warning-fg"
                  : "bg-muted/40 text-muted-foreground",
              ])}
            >
              <Dynamic is={banner.icon} className="mt-0.5 size-4 shrink-0" />
              {banner.text}
            </div>
          ) : null}
          {selection.length ? (
            <div className="bg-muted/40 flex h-10 shrink-0 items-center gap-1 border-b px-3 text-xs">
              <span className="mr-2 font-medium">
                {t("files.selected", { count: selection.length, n: selection.length })}
              </span>
              {writable ? (
                <Button
                  variant="ghost"
                  size="xs"
                  onClick={() => {
                    askArchive(selection);
                  }}
                >
                  <Archive />
                  {t("files.actions.archive")}
                </Button>
              ) : null}
              {writable ? (
                <Button
                  variant="ghost"
                  size="xs"
                  onClick={() => {
                    askPerm(selection);
                  }}
                >
                  <KeyRound />
                  {t("files.actions.perm")}
                </Button>
              ) : null}
              {writable ? (
                <Button
                  variant="outline"
                  size="xs"
                  onClick={() => {
                    askRemove(selection);
                  }}
                >
                  <Trash2 />
                  {t("common.delete")}
                </Button>
              ) : null}
              <Button
                variant="ghost"
                size="icon-xs"
                aria-label={t("common.close")}
                onClick={() => {
                  setSelected(new Set());
                }}
                className="ml-auto"
              >
                <X />
              </Button>
            </div>
          ) : null}
          <div className="relative flex min-h-0 flex-1">
            <ContextMenu>
              <ContextMenuTrigger
                render={
                  <div
                    onContextMenuCapture={() => {
                      setCtxEntry(null);
                    }}
                    className={cn([
                      "min-w-0 flex-1 overflow-auto transition-opacity duration-200",
                      held.dim && "opacity-60",
                    ])}
                  />
                }
              >
                {deep && q.trim() ? (
                  <div className="text-muted-foreground flex items-center gap-2 border-b px-4 py-2 text-xs">
                    <Search className="size-3.5" />{" "}
                    {search.data?.truncated
                      ? t("files.searchTruncated", {
                          q: q.trim(),
                        })
                      : t("files.searchIn", {
                          q: q.trim(),
                        })}{" "}
                    <TextButton
                      muted
                      onClick={() => {
                        setDeep(false);
                      }}
                      className="ml-auto"
                    >
                      {t("files.searchBack")}
                    </TextButton>
                  </div>
                ) : null}
                <table className={cn(["w-full border-collapse", opened ? "" : "sm:min-w-[560px]"])}>
                  <thead className="bg-background sticky top-0 z-[1]">
                    <tr className="bg-muted/50 border-b">
                      <th className="w-8 pl-4">
                        <Checkbox
                          checked={allSelected}
                          aria-label={t("files.selectAll")}
                          disabled={!entries.length}
                          onCheckedChange={(v) => toggleAll(v === true)}
                        />
                      </th>
                      <th className="text-muted-foreground h-9 w-full px-2 text-left text-xs font-medium">
                        {t("files.col.name")}
                      </th>
                      <th className="text-muted-foreground px-2 text-right text-xs font-medium">
                        {t("files.col.size")}
                      </th>
                      {!opened ? (
                        <th className="text-muted-foreground hidden px-2 text-left text-xs font-medium sm:table-cell">
                          {t("files.col.perm")}
                        </th>
                      ) : null}
                      {!opened ? (
                        <th className="text-muted-foreground hidden px-2 text-left text-xs font-medium lg:table-cell">
                          {t("files.col.owner")}
                        </th>
                      ) : null}
                      <th className="text-muted-foreground px-2 text-left text-xs font-medium">
                        {t("files.col.mtime")}
                      </th>
                      <th className="w-10 pr-2" />
                    </tr>
                  </thead>
                  <tbody>
                    {busyList && !entries.length
                      ? Array.from({ length: 6 }, (_, i) => i + 1).map((i) => (
                          <tr key={i} className="border-b">
                            <td colSpan={7} className="px-4 py-2">
                              <Skeleton className="h-5" />
                            </td>
                          </tr>
                        ))
                      : null}
                    {entries.map((e) => (
                      <tr
                        key={e.path}
                        onClick={() => {
                          activate(e);
                        }}
                        onDragOver={() => {
                          onRowDrag(e);
                        }}
                        onContextMenu={() => {
                          setCtxEntry(e);
                        }}
                        className={cn([
                          "group border-accent cursor-pointer border-b",
                          dropTarget === e.path
                            ? "bg-primary/10 outline-primary outline-2 -outline-offset-2"
                            : opened === e.path
                              ? "bg-muted"
                              : selected.has(e.path)
                                ? "bg-muted/50"
                                : "hover:bg-muted/40",
                        ])}
                      >
                        <td
                          onClick={(ev) => {
                            ev.stopPropagation();
                          }}
                          className="w-8 pl-4"
                        >
                          <Checkbox
                            checked={selected.has(e.path)}
                            aria-label={e.name}
                            onCheckedChange={(v) => toggle(e, v === true)}
                          />
                        </td>
                        <td className="max-w-0 px-2 py-1.75">
                          <div className="flex min-w-0 items-center gap-2.5">
                            <Dynamic
                              is={fileIcon(e)}
                              className={cn([
                                "size-4 shrink-0",
                                isDirLike(e) ? "text-foreground/80" : "text-muted-foreground",
                              ])}
                            />
                            <span
                              className={cn([
                                "truncate text-xs",
                                isDirLike(e) ? "font-medium" : "",
                              ])}
                            >
                              {e.name}
                            </span>
                            {e.link ? (
                              <span className="text-muted-foreground truncate font-mono text-xs">
                                {"→ "}
                                {e.link}
                              </span>
                            ) : null}
                            {e.tag ? <Badge variant="outline">{tagLabel(e.tag)}</Badge> : null}
                            {deep && q.trim() ? (
                              <span className="text-muted-foreground/70 truncate font-mono text-xs">
                                {parentPath(e.path)}
                              </span>
                            ) : null}
                          </div>
                        </td>
                        <td className="text-muted-foreground px-2 py-1.75 text-right text-xs whitespace-nowrap tabular-nums">
                          {e.type !== "dir" ? (
                            formatSize(e.size)
                          ) : sizing.has(e.path) ? (
                            <Spinner className="ml-auto size-3" />
                          ) : e.usage ? (
                            <span
                              className="text-foreground/80"
                              title={t("files.usage.title", {
                                count: e.usage.files,
                                when: formatRelative(e.usage.at),
                              })}
                            >
                              {e.usage.partial ? "≥ " : ""}
                              {formatSize(e.usage.size)}
                            </span>
                          ) : e.items !== undefined ? (
                            t("files.items", { count: e.items })
                          ) : (
                            "—"
                          )}
                        </td>
                        {!opened ? (
                          <td className="text-foreground/80 hidden px-2 py-1.75 font-mono text-xs whitespace-nowrap sm:table-cell">
                            {e.mode}
                          </td>
                        ) : null}
                        {!opened ? (
                          <td className="text-muted-foreground hidden px-2 py-1.75 text-xs whitespace-nowrap lg:table-cell">
                            {e.owner}
                            {e.group !== e.owner ? (
                              <span className="text-muted-foreground/70">:{e.group}</span>
                            ) : null}
                          </td>
                        ) : null}
                        <td
                          title={formatDate(e.mtime)}
                          className="text-muted-foreground px-2 py-1.75 text-xs whitespace-nowrap"
                        >
                          {formatRelative(e.mtime)}
                        </td>
                        <td
                          onClick={(ev) => {
                            ev.stopPropagation();
                          }}
                          className="pr-2"
                        >
                          <DropdownMenu>
                            <DropdownMenuTrigger
                              render={
                                <Button
                                  variant="ghost"
                                  size="icon-xs"
                                  aria-label={t("files.actions.more")}
                                  className="focus-visible:opacity-100 data-popup-open:opacity-100 sm:opacity-0 sm:group-hover:opacity-100"
                                />
                              }
                            >
                              <Ellipsis />
                            </DropdownMenuTrigger>
                            <DropdownMenuContent align="end">
                              {entryActions(e).map((a) => (
                                <Fragment key={a.key}>
                                  {a.sep ? <DropdownMenuSeparator /> : null}
                                  <DropdownMenuItem
                                    variant={a.destructive ? "destructive" : "default"}
                                    onClick={a.run}
                                  >
                                    <Dynamic is={a.icon} />
                                    {a.label}
                                  </DropdownMenuItem>
                                </Fragment>
                              ))}
                            </DropdownMenuContent>
                          </DropdownMenu>
                        </td>
                      </tr>
                    ))}
                  </tbody>
                </table>
                {listing.isError && !(deep && q.trim()) ? (
                  <div className="flex flex-col items-center gap-2 p-12 text-center">
                    <CircleAlert className="text-muted-foreground size-6" />
                    <span className="text-muted-foreground text-sm">
                      {describeError(listing.error)}
                    </span>
                    <Button
                      variant="outline"
                      onClick={() => {
                        go(parentPath(path));
                      }}
                    >
                      {t("files.up")}
                    </Button>
                  </div>
                ) : !busyList && !entries.length ? (
                  <EmptyRow
                    className="py-12"
                    action={
                      q.trim() && !deep ? (
                        <Button
                          variant="outline"
                          onClick={() => {
                            setDeep(true);
                          }}
                        >
                          <Search />
                          {t("files.searchDeep")}
                        </Button>
                      ) : undefined
                    }
                  >
                    {q.trim() ? t("files.noMatch") : t("files.empty")}
                  </EmptyRow>
                ) : null}
                {search.isFetching && deep ? (
                  <div className="flex justify-center p-4">
                    <Spinner className="text-muted-foreground" />
                  </div>
                ) : null}
              </ContextMenuTrigger>
              <ContextMenuContent className="w-52">
                {ctxActions.map((a) => (
                  <Fragment key={a.key}>
                    {a.sep ? <ContextMenuSeparator /> : null}
                    <ContextMenuItem
                      variant={a.destructive ? "destructive" : "default"}
                      onClick={a.run}
                    >
                      <Dynamic is={a.icon} />
                      {a.label}
                    </ContextMenuItem>
                  </Fragment>
                ))}
              </ContextMenuContent>
            </ContextMenu>
            {opened ? (
              <FileEditor
                key={opened}
                path={opened}
                onClose={closeFile}
                onDownload={(p) => void download(p)}
                onSaved={() => void refresh()}
                className="bg-background absolute inset-0 z-[2] border-l lg:static lg:z-auto lg:flex-[1.3]"
              />
            ) : null}
            {dragging ? (
              <div
                className={cn([
                  "pointer-events-none absolute inset-2 z-[3] flex items-end justify-center rounded-lg border-2 border-dashed pb-6",
                  dropTarget ? "border-transparent" : "border-primary bg-primary/[0.03]",
                ])}
              >
                <span className="bg-primary text-primary-foreground flex items-center gap-2 rounded-full px-3.5 py-1.5 text-sm font-medium shadow-lg">
                  <Upload className="size-4" />
                  {t("files.dropHere", {
                    path: baseName(dropTarget || path),
                  })}
                </span>
              </div>
            ) : null}
          </div>
          <div className="text-muted-foreground flex h-8 shrink-0 items-center gap-4 border-t px-4 text-xs">
            <span>
              {t("files.count", { count: deep && q.trim() ? entries.length : total })}
              {entries.length === total || (deep && q.trim())
                ? ` · ${formatSize(totalSize)}`
                : null}
            </span>
            {listing.data?.truncated ? (
              <span className="text-warning-fg">{t("files.truncated")}</span>
            ) : null}
            {currentPlace ? (
              <span className="hidden sm:inline">{placeLabel(currentPlace)}</span>
            ) : null}
            <span className="ml-auto hidden xl:inline">{t("files.trashNote")}</span>
            {!(deep && q.trim()) && (
              <span className="ml-auto xl:ml-0">
                <FilePager
                  total={total}
                  page={page}
                  size={pageSize}
                  onPage={turnPage}
                  onSize={resize}
                />
              </span>
            )}
          </div>
        </div>
      )}
      <UploadPanel />
      <PathDialog
        open={dialogOpen}
        onOpenChange={setDialogOpen}
        {...dialogProps}
        busy={dialogBusy}
        error={dialogError}
        onSubmit={(v) => void submitDialog(v)}
      >
        {dialog?.kind === "extract" ? (
          <div className="flex items-center gap-2">
            <Checkbox
              id="extract-overwrite"
              checked={extractOverwrite}
              onCheckedChange={(v) => setExtractOverwrite(v === true)}
            />
            <Label htmlFor="extract-overwrite" className="font-normal">
              {t("files.dialogs.overwrite")}
            </Label>
          </div>
        ) : null}
      </PathDialog>
      <ConfirmDialog
        open={removeOpen}
        onOpenChange={setRemoveOpen}
        title={
          removeList.length === 1
            ? t("files.remove.titleOne", {
                name: removeList[0]?.name,
              })
            : t("files.remove.titleMany", { count: removeList.length })
        }
        message={permanent ? t("files.remove.permanentText") : t("files.remove.trashText")}
        action={permanent ? t("files.remove.permanent") : t("files.remove.toTrash")}
        busy={removeBusy}
        error={removeError}
        onConfirm={() => void remove()}
      >
        <div className="flex items-center gap-2">
          <Checkbox
            id="remove-permanent"
            checked={permanent}
            onCheckedChange={(v) => setPermanent(v === true)}
          />
          <Label htmlFor="remove-permanent" className="font-normal">
            {t("files.remove.skipTrash")}
          </Label>
        </div>
      </ConfirmDialog>
      <PermDialog
        open={permOpen}
        onOpenChange={setPermOpen}
        entries={permList}
        onDone={() => void refresh()}
      />
      <ArchiveDialog
        open={archiveOpen}
        onOpenChange={setArchiveOpen}
        entries={archiveList}
        dir={path}
        onStarted={(id) => jobStarted(id, t("files.archiving"))}
      />
    </div>
  );
}
