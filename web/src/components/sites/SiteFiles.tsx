import EmptyRow from "@/components/EmptyRow";
import { useState } from "react";
import { produce } from "immer";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { RouterLink } from "@/lib/nav";
import { Dynamic } from "@/lib/dynamic";
import { File, Folder, Play, TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  chmodFiles,
  chownFiles,
  getFileOwners,
  getSiteFilesAccess,
  listFiles,
  statFile,
} from "@/api/gen";
import { ApiError } from "@/api/http";
import FormSection from "@/components/FormSection";
import CodeView from "@/components/CodeView";
import ConfirmDialog from "@/components/ConfirmDialog";
import DirPicker from "@/components/DirPicker";
import SegmentedControl from "@/components/SegmentedControl";
import AccountPicker from "@/components/files/AccountPicker";
import { useSiteEditor } from "@/components/sites/editor";
import SiteReads from "@/components/sites/SiteReads";
import KernelDenials from "@/components/webserver/KernelDenials";
import { queries } from "@/queries";
import { shellQuote } from "@/lib/shell";
import {
  Alert,
  AlertAction,
  AlertDescription,
  AlertTitle,
  ErrorAlert,
} from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
  FieldSeparator,
} from "@/components/ui/field";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { describeError, notifySuccess } from "@/composables/feedback";
import { atNode } from "@/composables/node";
import { withSudo } from "@/composables/sudo";
import { tx } from "@/i18n";

const skipSecrets = String.raw`\( -name .env -o -name '.env.*' \) -prune -o`;
const secretName = (name: string) => name === ".env" || name.startsWith(".env.");

export default function SiteFiles() {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const { site, draft, setDraft, errors } = useSiteEditor();
  const rootErr = errors["spec.root"];
  const kernel = useQuery(queries.webServerKernel());
  const dir = site.dir ?? "";
  const stat = useQuery({
    queryKey: ["files", "stat", dir],
    queryFn: async () =>
      (
        await statFile({
          query: {
            path: dir,
          },
        })
      ).data,
    enabled: !!dir,
    retry: false,
  });
  const listing = useQuery({
    queryKey: ["files", "list", dir],
    queryFn: async () =>
      (
        await listFiles({
          query: {
            path: dir,
            limit: 1000,
          },
        })
      ).data,
    enabled: !!stat.data,
  });
  const owners = useQuery({
    queryKey: ["files", "owners"],
    queryFn: async () => (await getFileOwners()).data,
    staleTime: 300_000,
  });
  const access = useQuery({
    queryKey: ["files", "site-access", site.id],
    queryFn: async () =>
      (
        await getSiteFilesAccess({
          path: {
            id: site.id,
          },
        })
      ).data,
    enabled: !!stat.data,
  });
  const worker = access.data?.worker;
  const workerGroup = worker ? worker.user || String(worker.gid) : "";
  const blocked = access.data?.reason && access.data.reason !== "missing" ? access.data : undefined;
  const missing = stat.error instanceof ApiError && stat.error.status === 404;
  const entries = (listing.data?.entries ?? []).slice(0, 30);
  const presets = [
    {
      value: "shared",
      dir: "755",
      file: "644",
    },
    {
      value: "group",
      dir: "750",
      file: "640",
    },
    {
      value: "team",
      dir: "775",
      file: "664",
    },
  ];
  const [form, updateForm] = useImmer({
    owner: "",
    group: "",
    preset: "shared",
    recursive: true,
    writable: [] as string[],
  });
  const [loaded, setLoaded] = useState(false);
  const [seenStat, setSeenStat] = useState<typeof stat.data>(undefined);
  if (stat.data !== seenStat) {
    const s = stat.data;
    setSeenStat(s);
    if (s && !loaded) {
      setLoaded(true);
      const perm = s.perm.slice(-3);
      updateForm((d) => {
        d.owner = s.owner;
        d.group = s.group;
        d.preset = presets.find((p) => p.dir === perm)?.value ?? "shared";
      });
    }
  }
  const preset = presets.find((p) => p.value === form.preset)!;
  const dirMode = "0" + preset.dir;
  const fileMode = "0" + preset.file;
  const writableDirMode = "0775";
  function toggleWritable(path: string, on: boolean) {
    updateForm((d) => {
      d.writable = on ? [...d.writable, path] : d.writable.filter((p) => p !== path);
    });
  }
  const command = (() => {
    const f = form;
    const r = f.recursive ? "-R " : "";
    const d = shellQuote(dir);
    const lines = [`chown ${r}${shellQuote(`${f.owner}:${f.group}`)} ${d}`];
    const tree = (p: string, dm: string, fm: string) =>
      `find ${p} ${skipSecrets} -type d -exec chmod ${dm} {} + && find ${p} ${skipSecrets} -type f -exec chmod ${fm} {} +`;
    if (f.recursive) lines.push(tree(d, dirMode, fileMode));
    else lines.push(`chmod ${dirMode} ${d}`);
    for (const w of f.writable) lines.push(tree(shellQuote(w), writableDirMode, "0664"));
    return lines.join("\n");
  })();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [confirmApply, setConfirmApply] = useState(false);
  function grantWorker() {
    const f = { ...form, group: workerGroup, preset: "group", recursive: true };
    updateForm(f);
    return apply(f);
  }
  async function apply(f = form) {
    const p = presets.find((x) => x.value === f.preset)!;
    const dirMode = "0" + p.dir;
    const fileMode = "0" + p.file;
    const at = atNode();
    setBusy(true);
    setError("");
    try {
      await withSudo(() =>
        chownFiles({
          ...at,
          body: {
            paths: [dir],
            owner: f.owner,
            group: f.group,
            recursive: f.recursive,
          },
        }),
      );
      await withSudo(() =>
        chmodFiles({
          ...at,
          body: {
            paths: [dir],
            mode: f.recursive ? fileMode : dirMode,
            dir_mode: dirMode,
            recursive: f.recursive,
          },
        }),
      );
      if (f.writable.length)
        await withSudo(() =>
          chmodFiles({
            ...at,
            body: {
              paths: f.writable,
              mode: "0664",
              dir_mode: writableDirMode,
              recursive: true,
            },
          }),
        );
      notifySuccess(t("sites.files.applied"));
      updateForm((d) => {
        d.writable = [];
      });
      setConfirmApply(false);
      setLoaded(false);
      await qc.invalidateQueries({
        queryKey: ["files"],
      });
    } catch (e) {
      setError(describeError(e));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <FormSection
        title={t("sites.files.title")}
        bodyClass="gap-5"
        description={
          <>
            <span className="font-mono text-xs">{dir}</span>
            {" · "}
            <RouterLink
              to={{
                path: "/files",
                query: {
                  path: dir,
                },
              }}
              className="underline underline-offset-2"
            >
              {t("sites.files.open")}
            </RouterLink>
          </>
        }
      >
        {(draft.type === "proxy" || draft.type === "static") && (
          <>
            <Field data-invalid={!!rootErr || undefined} className="sm:max-w-[calc(50%-0.5rem)]">
              <FieldLabel htmlFor="f-root">{t("sites.publicRoot")}</FieldLabel>
              <DirPicker
                id="f-root"
                value={draft.spec.root}
                onValueChange={(v) =>
                  setDraft(
                    produce((d) => {
                      d.spec.root = v;
                    }),
                  )
                }
                base={dir}
                placeholder="public"
                invalid={!!rootErr}
              />
              <FieldDescription>
                {t(draft.type === "static" ? "sites.rootHint" : "sites.proxyRootHint")}
              </FieldDescription>
              {(draft.spec.root === "." || draft.spec.root === "./") && (
                <p className="text-warning-fg text-sm">{t("sites.rootWholeDir")}</p>
              )}
              {rootErr && <FieldError>{rootErr}</FieldError>}
            </Field>
            <SiteReads dir={dir} />
            <FieldSeparator />
          </>
        )}
        {stat.isPending && !!dir ? (
          <Skeleton className="h-48" />
        ) : missing ? (
          <p className="text-muted-foreground text-sm">{t("sites.files.missing")}</p>
        ) : stat.isError ? (
          <ErrorAlert>{describeError(stat.error)}</ErrorAlert>
        ) : (
          stat.data && (
            <FieldGroup className="gap-5">
              {blocked && (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertTitle>{t("sites.files.blocked")}</AlertTitle>
                  <AlertDescription>
                    {tx(`sites.files.blockedReason.${blocked.reason}`)}{" "}
                    <span className="font-mono text-xs break-all">{blocked.path}</span>
                  </AlertDescription>
                  <AlertAction>
                    {(blocked.path === dir || blocked.path?.startsWith(`${dir}/`)) && (
                      <Button
                        variant="outline"
                        disabled={busy || !workerGroup}
                        onClick={() => {
                          void grantWorker();
                        }}
                      >
                        {t("sites.files.grant")}
                      </Button>
                    )}
                  </AlertAction>
                </Alert>
              )}
              <div className="grid gap-4 sm:grid-cols-2">
                <Field>
                  <FieldLabel>{t("sites.files.owner")}</FieldLabel>
                  <AccountPicker
                    value={form.owner}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.owner = v;
                      })
                    }
                    kind="user"
                    label={t("sites.files.owner")}
                    accounts={owners.data?.users ?? []}
                    current={{
                      name: stat.data.owner,
                      id: stat.data.uid,
                    }}
                  />
                </Field>
                <Field>
                  <FieldLabel>{t("sites.files.group")}</FieldLabel>
                  <AccountPicker
                    value={form.group}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.group = v;
                      })
                    }
                    kind="group"
                    label={t("sites.files.group")}
                    accounts={owners.data?.groups ?? []}
                    current={{
                      name: stat.data.group,
                      id: stat.data.gid,
                    }}
                  />
                </Field>
              </div>
              <Field>
                <FieldLabel>{t("sites.files.mode")}</FieldLabel>
                <SegmentedControl
                  value={form.preset}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.preset = v;
                    })
                  }
                  options={presets.map((p) => ({
                    value: p.value,
                    label: `${p.dir} / ${p.file}`,
                    title: tx(`sites.files.presets.${p.value}`),
                  }))}
                />
                <FieldDescription>
                  {tx(`sites.files.presets.${form.preset}`)}{" "}
                  {worker &&
                    t("sites.files.workerHint", {
                      user: worker.user ?? "",
                      uid: worker.uid,
                      gid: worker.gid,
                    })}
                </FieldDescription>
              </Field>
              <Field orientation="horizontal">
                <FieldContent>
                  <FieldLabel htmlFor="f-rec">{t("sites.files.recursive")}</FieldLabel>
                  <FieldDescription>
                    {t("sites.files.recursiveHint", {
                      dir: dirMode,
                      file: fileMode,
                    })}
                  </FieldDescription>
                </FieldContent>
                <Switch
                  id="f-rec"
                  checked={form.recursive}
                  onCheckedChange={(v) =>
                    updateForm((d) => {
                      d.recursive = v;
                    })
                  }
                />
              </Field>
              <Field>
                <FieldLabel>{t("sites.files.contents")}</FieldLabel>
                <div className="scrollbar-thin max-h-72 divide-y overflow-y-auto rounded-lg border">
                  {entries.length === 0 && (
                    <EmptyRow className="py-4">{t("sites.files.empty")}</EmptyRow>
                  )}
                  {entries.map((e) => (
                    <label key={e.path} className="flex items-center gap-3 px-3 py-2 text-xs">
                      {e.type === "dir" && !secretName(e.name) ? (
                        <Checkbox
                          checked={form.writable.includes(e.path)}
                          aria-label={t("sites.files.writable")}
                          onCheckedChange={(v) => toggleWritable(e.path, v === true)}
                        />
                      ) : (
                        <span className="size-4 shrink-0" />
                      )}
                      <Dynamic
                        is={e.type === "dir" ? Folder : File}
                        className="text-muted-foreground size-4 shrink-0"
                      />
                      <span className="min-w-0 flex-1 truncate font-mono text-xs">
                        {e.name}
                        {e.type === "dir" ? "/" : ""}
                      </span>
                      <span className="text-muted-foreground shrink-0 font-mono text-xs">
                        {e.mode}
                      </span>
                      <span className="text-muted-foreground hidden shrink-0 font-mono text-xs sm:inline">
                        {e.owner}:{e.group}
                      </span>
                    </label>
                  ))}
                </div>
                <FieldDescription>{t("sites.files.writableHint")}</FieldDescription>
              </Field>
              <CodeView text={command} title="sh" />
              {error && <ErrorAlert>{error}</ErrorAlert>}
              <Button
                disabled={busy || !form.owner || !form.group}
                onClick={() => {
                  setConfirmApply(true);
                }}
                className="self-start"
              >
                {busy ? <Spinner swap /> : <Play />}
                {t("sites.files.apply")}
              </Button>
            </FieldGroup>
          )
        )}
      </FormSection>
      {kernel.data && <KernelDenials site={site.name} reading={kernel.data.denials} />}
      <ConfirmDialog
        open={confirmApply}
        onOpenChange={setConfirmApply}
        title={t("sites.files.apply")}
        message={t("sites.files.applyConfirm", {
          dir,
        })}
        action={t("sites.files.apply")}
        destructive={false}
        busy={busy}
        onConfirm={() => {
          void apply();
        }}
      />
    </>
  );
}
