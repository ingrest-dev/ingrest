import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { produce } from "immer";
import { useQuery } from "@tanstack/react-query";
import { ChevronRight, Code, FileCode2, PencilLine, Plus, Trash2 } from "lucide-react";
import FrontBlockedAlert from "@/components/sites/FrontBlockedAlert";
import { getSiteConfig, type Location, type Spec, type Upstream } from "@/api/gen";
import { cn } from "@/lib/utils";
import CodeEditor from "@/components/CodeEditor";
import FormSection from "@/components/FormSection";
import RootSheet from "@/components/sites/RootSheet";
import RouteConfigDialog from "@/components/sites/RouteConfigDialog";
import RouteSheet from "@/components/sites/RouteSheet";
import SiteTypeSelect from "@/components/sites/SiteTypeSelect";
import {
  addUpstream,
  countChanges,
  draftOf,
  normalize,
  useSiteEditor,
} from "@/components/sites/editor";
import {
  appendRaw,
  deployRoute,
  hasRawRoot,
  matchMark,
  NEW_UPSTREAM,
  newRoute,
  routeText,
  type RouteKind,
} from "@/components/sites/routes";
import { Badge } from "@/components/kit/badge";
import { RowButton } from "@/components/kit/row-button";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { FieldDescription, FieldError } from "@/components/ui/field";
import {
  ActionsTrigger,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/kit/dropdown-menu";

type Editing = { index: number | null; root: boolean; route: Location; key: number };
type Viewing = { route: Location; root: boolean; key: number };

const variables = [
  "ingrest_country",
  "ingrest_asn",
  "ingrest_asn_org",
  "ingrest_request_id",
  "ingrest_hidden",
] as const;

const tuningKeys = [
  "connect_timeout",
  "read_timeout",
  "send_timeout",
  "buffer_size",
  "no_buffering",
  "no_request_buffering",
  "retry",
] as const;

function rootOf(spec: Spec): Location {
  const p = spec.proxy ?? {};
  const l: Location = {
    path: "/",
    action: "proxy",
    upstream: p.upstream,
    https: p.https,
    host: p.host,
  };
  for (const k of tuningKeys) Object.assign(l, { [k]: p[k] });
  return l;
}

function rootSpec(spec: Spec) {
  return { proxy: spec.proxy, static: spec.static, redirect: spec.redirect };
}

function upstreamUsed(spec: Spec, site: string, name: string) {
  return (
    spec.proxy?.upstream === name ||
    spec.stream?.upstream === name ||
    !!spec.locations?.some((l) => l.upstream === name) ||
    (spec.raw ?? "").split(/[^\w.-]+/).includes(`${site}_${name}`)
  );
}

type RowProps = {
  path: string;
  summary: string;
  errors?: string[];
  badges?: ReactNode;
  disabled?: boolean;
  onEdit?: () => void;
  onConfig?: () => void;
  menu?: ReactNode;
};

function RouteRow({
  path,
  summary,
  errors = [],
  badges,
  disabled,
  onEdit,
  onConfig,
  menu,
}: RowProps) {
  const { t } = useTranslation();
  return (
    <li className="flex items-center gap-2 py-2.5 pr-2.5 pl-4">
      <RowButton
        disabled={disabled || !onEdit}
        onClick={onEdit}
        className="flex min-w-0 flex-1 flex-col gap-0.5 rounded-md text-left"
      >
        <span
          className={cn([
            "truncate font-mono text-sm font-medium",
            errors.length > 0 && "text-destructive",
          ])}
        >
          {path}
        </span>
        <span className="text-muted-foreground truncate text-xs">{summary}</span>
        {errors.map((m) => (
          <span key={m} className="text-destructive text-xs">
            {m}
          </span>
        ))}
      </RowButton>
      {badges && (
        <div className="flex shrink-0 flex-wrap items-center justify-end gap-1">{badges}</div>
      )}
      {onConfig && (
        <Button variant="ghost" size="sm" title={t("sites.routes.config")} onClick={onConfig}>
          <FileCode2 />
          <span className="max-sm:sr-only">{t("sites.routes.config")}</span>
        </Button>
      )}
      {onEdit && !disabled && (
        <Button variant="ghost" size="sm" title={t("sites.routes.editAction")} onClick={onEdit}>
          <PencilLine />
          <span className="max-sm:sr-only">{t("sites.routes.editAction")}</span>
        </Button>
      )}
      {menu && (
        <DropdownMenu>
          <ActionsTrigger />
          <DropdownMenuContent align="end">{menu}</DropdownMenuContent>
        </DropdownMenu>
      )}
    </li>
  );
}

export default function SiteRouting() {
  const { t } = useTranslation();
  const { site, draft, setDraft, errors } = useSiteEditor();
  const spec = draft.spec;
  const config = useQuery({
    queryKey: ["sites", site.id, "config", site.updated_at],
    queryFn: async () => (await getSiteConfig({ path: { id: site.id } })).data,
  });
  const [editing, setEditing] = useState<Editing | null>(null);
  const [open, setOpen] = useState(false);
  const [rootSheet, setRootSheet] = useState<number | null>(null);
  const [viewing, setViewing] = useState<Viewing | null>(null);
  const [varsOpen, setVarsOpen] = useState(false);
  const routes = (spec.locations ?? [])
    .map((l, i) => ({ l, i }))
    .filter(({ l }) => l.action !== "inherit");
  const saved = site.spec.locations ?? [];
  const rawRoot = hasRawRoot(spec.raw);
  const rootChanged =
    draft.type !== site.type || countChanges(rootSpec(site.spec), rootSpec(spec)) > 0;
  const rootText = config.data?.root ?? "";
  function routeErrors(prefix: string) {
    return Object.entries(errors)
      .filter(([k]) => k === prefix || k.startsWith(`${prefix}.`) || k.startsWith(`${prefix}[`))
      .map(([, m]) => m);
  }
  function upstreamErrors(name: string | undefined) {
    const at = name ? (spec.upstreams ?? []).findIndex((u) => u.name === name) : -1;
    return at < 0 ? [] : routeErrors(`spec.upstreams[${at}]`);
  }
  function edit(index: number | null, route: Location, root = false) {
    setEditing({ index, root, route, key: Date.now() });
    setOpen(true);
  }
  function add(kind: RouteKind) {
    edit(null, newRoute(kind, spec));
  }
  function save(route: Location, address: string, upstream?: Upstream) {
    const index = editing?.index ?? null;
    const root = !!editing?.root;
    setDraft(
      produce((d) => {
        const r = { ...route };
        if (r.upstream === NEW_UPSTREAM) {
          const name = addUpstream(d.spec);
          d.spec.upstreams!.find((u) => u.name === name)!.servers = [{ address }];
          r.upstream = name;
        } else if (upstream && r.upstream === upstream.name) {
          const at = (d.spec.upstreams ?? []).findIndex((u) => u.name === upstream.name);
          if (at >= 0) d.spec.upstreams![at] = upstream;
        }
        if (root) {
          const p: NonNullable<Spec["proxy"]> = {
            upstream: r.upstream,
            https: r.https,
            host: r.host,
          };
          for (const k of tuningKeys) Object.assign(p, { [k]: r[k] });
          d.spec.proxy = p;
          return;
        }
        const list = d.spec.locations ?? [];
        if (index === null) list.push(r);
        else list[index] = r;
        d.spec.locations = list;
      }),
    );
    setOpen(false);
  }
  function drop(d: { spec: Spec }, i: number) {
    const name = d.spec.locations?.[i]?.upstream;
    const next = (d.spec.locations ?? []).filter((_, j) => j !== i);
    d.spec.locations = next.length ? next : undefined;
    return name;
  }
  function remove(i: number) {
    setDraft(
      produce((d) => {
        const name = drop(d, i);
        if (
          name &&
          !deployRoute({ path: "", action: "proxy", upstream: name }) &&
          !upstreamUsed(d.spec, site.name, name)
        ) {
          const ups = (d.spec.upstreams ?? []).filter((u) => u.name !== name);
          d.spec.upstreams = ups.length ? ups : undefined;
        }
      }),
    );
  }
  function rewrite(i: number | null, text: string) {
    setDraft(
      produce((d) => {
        if (i !== null) drop(d, i);
        d.spec.raw = appendRaw(d.spec.raw, text);
      }),
    );
  }
  function changed(l: Location) {
    const before = saved.find(
      (s) => (s.match ?? "prefix") === (l.match ?? "prefix") && s.path === l.path,
    );
    return !before || countChanges(before, l) > 0;
  }
  function target(l: Location) {
    const up = spec.upstreams?.find((u) => u.name === l.upstream);
    const addr = up?.discovery
      ? t("sites.routes.discovery")
      : (up?.servers ?? []).map((s) => s.address).join(", ");
    return `${l.upstream ?? ""}${addr ? ` (${addr})` : ""}`;
  }
  function summary(l: Location) {
    return `${t(`sites.routes.kinds.${l.action}`)} → ${target(l)}`;
  }
  function rootSummary() {
    if (rawRoot) return t("sites.routes.root.raw");
    if (draft.type === "static") return t("sites.routes.root.files");
    if (draft.type === "redirect")
      return `${spec.redirect?.status ?? 301} → ${spec.redirect?.url ?? ""}`;
    return spec.proxy?.upstream ? summary(rootOf(spec)) : t("sites.routes.root.noneSummary");
  }
  const pendingEdits = countChanges(normalize(draft), normalize(draftOf(site))) > 0;
  const viewText = !viewing
    ? ""
    : viewing.root
      ? rootText
      : routeText(config.data?.routes, viewing.route);
  const viewChanged = !!viewing && (viewing.root ? rootChanged : changed(viewing.route));
  const viewEditable = !!viewing && !deployRoute(viewing.route) && !!viewText && !pendingEdits;
  const viewHint = !viewing
    ? ""
    : viewChanged
      ? t("sites.routes.viewPending")
      : viewEditable
        ? t("sites.routes.editHint")
        : pendingEdits && !deployRoute(viewing.route)
          ? t("sites.conf.applyFirst")
          : t("sites.routes.viewHint");
  const upstreamNames = (spec.upstreams ?? []).map((u) => `${site.name}_${u.name}`);
  const root = rootOf(spec);
  return (
    <>
      <FrontBlockedAlert block={config.data?.front_blocked} />
      <FormSection
        title={t("sites.routes.title")}
        description={t("sites.routes.titleHint")}
        bodyClass="gap-0 p-0"
        action={
          <div className="flex flex-wrap justify-end gap-2">
            <SiteTypeSelect />
            <DropdownMenu>
              <DropdownMenuTrigger render={<Button variant="outline" />}>
                <Plus />
                {t("sites.routes.addMenu")}
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                {(["proxy", "fastcgi"] as const).map((k) => (
                  <DropdownMenuItem
                    key={k}
                    onClick={() => {
                      add(k);
                    }}
                  >
                    {t(`sites.routes.kinds.${k}`)}
                  </DropdownMenuItem>
                ))}
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        }
      >
        <ul className="divide-y">
          <RouteRow
            path="/"
            summary={rootSummary()}
            errors={[
              ...routeErrors("spec.proxy"),
              ...routeErrors("spec.static"),
              ...routeErrors("spec.redirect"),
              ...(draft.type === "proxy" ? upstreamErrors(spec.proxy?.upstream) : []),
            ]}
            badges={
              rawRoot ? undefined : draft.type === "proxy" && spec.proxy?.https ? (
                <Badge variant="outline">HTTPS</Badge>
              ) : draft.type === "static" && spec.static?.spa ? (
                <Badge variant="outline">SPA</Badge>
              ) : draft.type === "static" && spec.static?.front_controller ? (
                <Badge variant="outline">index.php</Badge>
              ) : undefined
            }
            onEdit={
              rawRoot
                ? undefined
                : () => {
                    if (draft.type === "proxy") edit(null, root, true);
                    else setRootSheet(Date.now());
                  }
            }
            onConfig={
              rawRoot
                ? undefined
                : () => {
                    setViewing({
                      route: { path: "/", action: "proxy" },
                      root: true,
                      key: Date.now(),
                    });
                  }
            }
            menu={
              rawRoot ? undefined : (
                <DropdownMenuItem
                  disabled={!rootText || rootChanged}
                  onClick={() => {
                    rewrite(null, rootText);
                  }}
                >
                  <Code />
                  {t("sites.routes.rewrite")}
                </DropdownMenuItem>
              )
            }
          />
          {routes.map(({ l, i }) => {
            const deploy = deployRoute(l);
            const text = routeText(config.data?.routes, l);
            return (
              <RouteRow
                key={i}
                path={`${matchMark(l)}${l.path}`}
                summary={summary(l)}
                errors={[...routeErrors(`spec.locations[${i}]`), ...upstreamErrors(l.upstream)]}
                disabled={deploy}
                badges={
                  deploy || l.https || l.strip_prefix || l.cache || l.no_buffering ? (
                    <>
                      {deploy && <Badge variant="secondary">{t("sites.routes.deploy")}</Badge>}
                      {l.https && <Badge variant="outline">HTTPS</Badge>}
                      {l.strip_prefix && (
                        <Badge variant="outline">{t("sites.routes.stripShort")}</Badge>
                      )}
                      {l.cache && <Badge variant="outline">{t("sites.routes.cacheShort")}</Badge>}
                      {l.no_buffering && (
                        <Badge variant="outline">{t("sites.routes.streamShort")}</Badge>
                      )}
                    </>
                  ) : undefined
                }
                onEdit={() => {
                  edit(i, l);
                }}
                onConfig={() => {
                  setViewing({ route: l, root: false, key: Date.now() });
                }}
                menu={
                  deploy ? undefined : (
                    <>
                      <DropdownMenuItem
                        disabled={!text || changed(l)}
                        onClick={() => {
                          rewrite(i, text);
                        }}
                      >
                        <Code />
                        {t("sites.routes.rewrite")}
                      </DropdownMenuItem>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem
                        variant="destructive"
                        onClick={() => {
                          remove(i);
                        }}
                      >
                        <Trash2 />
                        {t("common.delete")}
                      </DropdownMenuItem>
                    </>
                  )
                }
              />
            );
          })}
        </ul>
      </FormSection>
      <FormSection title={t("sites.routes.raw.title")} description={t("sites.routes.raw.hint")}>
        <div className="flex flex-col gap-2">
          <div
            className={cn([
              "h-72 overflow-hidden rounded-lg border",
              errors["spec.raw"] && "border-destructive",
            ])}
          >
            <CodeEditor
              value={spec.raw ?? ""}
              language="nginx"
              nginxContext="server"
              label={t("sites.routes.raw.title")}
              placeholder={`location /files/ {\n    root ${site.dir ?? `/srv/sites/${site.name}`}/files;\n}`}
              onValueChange={(v: string) => {
                setDraft(
                  produce((d) => {
                    d.spec.raw = v || undefined;
                  }),
                );
              }}
            />
          </div>
          {errors["spec.raw"] && <FieldError>{errors["spec.raw"]}</FieldError>}
          <FieldDescription>{t("sites.routes.raw.sudo")}</FieldDescription>
        </div>
        <Collapsible open={varsOpen} onOpenChange={setVarsOpen} className="border-t pt-4">
          <CollapsibleTrigger render={<Button variant="ghost" className="-ml-2" />}>
            <ChevronRight className={cn(["transition-transform", varsOpen && "rotate-90"])} />
            {t("sites.routes.vars.title")}
          </CollapsibleTrigger>
          <CollapsibleContent className="flex flex-col gap-4 pt-3 text-sm">
            <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
              {variables.map((v) => (
                <div key={v} className="contents">
                  <dt className="font-mono text-xs">{`$${v}`}</dt>
                  <dd className="text-muted-foreground">{t(`sites.routes.vars.${v}`)}</dd>
                </div>
              ))}
              {upstreamNames.length > 0 && (
                <div className="contents">
                  <dt className="font-mono text-xs">{upstreamNames.join(", ")}</dt>
                  <dd className="text-muted-foreground">
                    {t("sites.routes.vars.upstreams", { example: upstreamNames[0] })}
                  </dd>
                </div>
              )}
            </dl>
            <ul className="text-muted-foreground flex list-disc flex-col gap-1 pl-5">
              <li>{t("sites.routes.vars.root")}</li>
              <li>{t("sites.routes.vars.duplicate")}</li>
              <li>{t("sites.routes.vars.standard")}</li>
            </ul>
          </CollapsibleContent>
        </Collapsible>
      </FormSection>
      {editing && (
        <RouteSheet
          key={editing.key}
          open={open}
          onOpenChange={setOpen}
          index={editing.index}
          root={editing.root}
          initial={editing.route}
          onSave={save}
        />
      )}
      {rootSheet !== null && (
        <RootSheet
          key={rootSheet}
          open
          onOpenChange={(v) => {
            if (!v) setRootSheet(null);
          }}
          onSave={(v) => {
            setDraft(
              produce((d) => {
                if (v.static) d.spec.static = v.static;
                if (v.redirect) d.spec.redirect = v.redirect;
              }),
            );
            setRootSheet(null);
          }}
        />
      )}
      {viewing && (
        <RouteConfigDialog
          key={viewing.key}
          route={viewing.route}
          text={viewText}
          editable={viewEditable}
          hint={viewHint}
          onClose={() => {
            setViewing(null);
          }}
        />
      )}
    </>
  );
}
