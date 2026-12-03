import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import { useState, Fragment, type ComponentProps } from "react";
import { ChevronRight, Folder, FolderOpen, House } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { listFiles } from "@/api/gen";
import { ApiError } from "@/api/http";
import { Button } from "@/components/ui/button";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import {
  AnchoredPopover,
  AnchoredPopoverContent,
  PopoverAnchor,
} from "@/components/kit/anchored-popover";
import { Spinner } from "@/components/kit/spinner";
import { describeError } from "@/composables/feedback";
import { RowButton } from "@/components/kit/row-button";

type Props = Omit<ComponentProps<typeof InputGroupInput>, "value" | "onChange" | "placeholder"> & {
  base: string;
  placeholder?: string;
  invalid?: boolean;
  value?: string | undefined;
  onValueChange?: (value: string | undefined) => void;
};
export default function DirPicker({
  base,
  placeholder,
  invalid,
  value: model,
  onValueChange,
  ...rest
}: Props) {
  const { t } = useTranslation();
  const [open, setOpenState] = useState(false);
  const [rel, setRel] = useState("");
  function setOpen(v: boolean) {
    if (v && !open)
      setRel((model || placeholder || "").replace(/^\.$/, "").replace(/^\/+|\/+$/g, ""));
    setOpenState(v);
  }
  const cwd = rel ? `${base}/${rel}` : base;
  const crumbs = rel ? rel.split("/") : [];
  const listing = useQuery({
    queryKey: ["files", "list", cwd],
    queryFn: async () =>
      (
        await listFiles({
          query: {
            path: cwd,
            limit: 1000,
          },
        })
      ).data,
    enabled: open,
    retry: false,
    staleTime: 10_000,
  });
  const missing = listing.error instanceof ApiError && listing.error.status === 404;
  const dirs = (listing.data?.entries ?? []).filter((e) => e.type === "dir" || e.link_dir);
  function enter(name: string) {
    setRel(rel ? `${rel}/${name}` : name);
  }
  function up(i: number) {
    setRel(crumbs.slice(0, i).join("/"));
  }
  function choose() {
    onValueChange?.(rel || ".");
    setOpen(false);
  }
  return (
    <AnchoredPopover open={open} onOpenChange={setOpen}>
      <PopoverAnchor render={<InputGroup />}>
        <InputGroupInput
          value={model ?? ""}
          {...rest}
          spellCheck="false"
          placeholder={placeholder}
          aria-invalid={invalid || undefined}
          onChange={(e) => {
            onValueChange?.(e.target.value || undefined);
          }}
          className={cn("font-mono", rest.className)}
        />
        <InputGroupAddon align="inline-end">
          <InputGroupButton
            size="icon-xs"
            title={t("dirPicker.browse")}
            onClick={() => {
              setOpen(!open);
            }}
          >
            <FolderOpen />
          </InputGroupButton>
        </InputGroupAddon>
      </PopoverAnchor>
      <AnchoredPopoverContent
        align="start"
        className="flex w-(--anchor-width) min-w-72 flex-col gap-2 p-2"
      >
        <nav className="scrollbar-thin -m-1 flex items-center gap-0.5 overflow-x-auto p-1 font-mono text-xs">
          <Button
            variant="ghost"
            size="xs"
            title={base}
            onClick={() => {
              up(0);
            }}
            className="shrink-0"
          >
            <House />
          </Button>
          {crumbs.map((c, i) => (
            <Fragment key={i}>
              <ChevronRight className="text-muted-foreground size-3 shrink-0" />
              <Button
                variant="ghost"
                size="xs"
                onClick={() => {
                  up(i + 1);
                }}
                className="shrink-0 font-mono"
              >
                {c}
              </Button>
            </Fragment>
          ))}
        </nav>
        <div className="scrollbar-thin flex max-h-64 min-h-24 flex-col overflow-y-auto rounded-md border">
          {listing.isPending ? (
            <div className="text-muted-foreground flex items-center gap-2 px-3 py-2.5 text-xs">
              <Spinner />
              {t("dirPicker.loading")}
            </div>
          ) : missing ? (
            <p className="text-muted-foreground px-3 py-2.5 text-sm">{t("dirPicker.missing")}</p>
          ) : listing.isError ? (
            <p className="text-destructive px-3 py-2.5 text-sm">{describeError(listing.error)}</p>
          ) : (
            !dirs.length && <EmptyRow className="py-4">{t("dirPicker.empty")}</EmptyRow>
          )}
          {dirs.map((d) => (
            <RowButton
              key={d.path}
              onClick={() => {
                enter(d.name);
              }}
              className="hover:bg-muted flex items-center gap-2 px-3 py-1.5 text-left font-mono text-xs"
            >
              <Folder className="text-muted-foreground size-3.5 shrink-0" />
              <span className="min-w-0 flex-1 truncate">{d.name}</span>
              <ChevronRight className="text-muted-foreground size-3.5 shrink-0" />
            </RowButton>
          ))}
        </div>
        <div className="flex items-center justify-between gap-2">
          <span className="text-muted-foreground min-w-0 truncate font-mono text-xs">
            {rel || "."}
          </span>
          <Button disabled={listing.isError && !missing} onClick={choose}>
            {t("dirPicker.choose")}
          </Button>
        </div>
      </AnchoredPopoverContent>
    </AnchoredPopover>
  );
}
