import KpiStrip from "@/components/KpiStrip";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { EyeOff, ExternalLink, Skull } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { getVulnAdvisory, type VulnAffected } from "@/api/gen";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDay, formatRelative } from "@/composables/datetime";
import { describeError } from "@/composables/feedback";
import IgnoreForm from "./IgnoreForm";
import { descriptionBlocks, epssText, severityVariant, targetIcons } from "./vulns";

type Props = {
  id?: string;
} & { open: boolean; onOpenChange?: (value: boolean) => void };
export default function AdvisorySheet({ id, open, onOpenChange }: Props) {
  const { t } = useTranslation();
  const detail = useQuery({
    queryKey: ["vuln-advisory", id],
    queryFn: async () =>
      (
        await getVulnAdvisory({
          path: {
            id: id!,
          },
        })
      ).data,
    enabled: open && !!id,
  });
  const a = detail.data;
  const groups = (() => {
    const m = new Map<
      string,
      {
        id: string;
        name: string;
        kind: VulnAffected["target_kind"];
        sites: string[];
        items: VulnAffected[];
      }
    >();
    for (const f of a?.affected ?? []) {
      const g = m.get(f.target_id) ?? {
        id: f.target_id,
        name: f.target_name,
        kind: f.target_kind,
        sites: f.sites.map((s) => s.name),
        items: [],
      };
      g.items.push(f);
      m.set(f.target_id, g);
    }
    return [...m.values()];
  })();
  const [ignoreOpen, setIgnoreOpen] = useState(false);
  const [shown, setShown] = useState({ open, id });
  if (shown.open !== open || shown.id !== id) {
    setShown({ open, id });
    if (open) setIgnoreOpen(false);
  }
  const [ignoreScope, setIgnoreScope] = useState<{
    pkg?: string;
    targetId?: string;
    targetName?: string;
  }>({});
  function ignore(f?: VulnAffected) {
    setIgnoreScope(
      f
        ? {
            pkg: f.pkg,
            targetId: f.target_id,
            targetName: f.target_name,
          }
        : {},
    );
    setIgnoreOpen(true);
  }
  const statusTone: Record<VulnAffected["status"], string> = {
    open: "",
    fixed: "text-success",
    ignored: "text-muted-foreground",
  };
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent size="md">
          {ignoreOpen && a ? (
            <IgnoreForm
              vulnId={a.id}
              {...ignoreScope}
              onBack={() => {
                setIgnoreOpen(false);
              }}
            />
          ) : (
            <>
              <SheetHeader>
                {a ? (
                  <div className="flex flex-wrap items-center gap-1.5">
                    <Badge variant={severityVariant[a.severity]} className="capitalize">
                      {a.severity}
                    </Badge>
                    {a.intel.kev ? (
                      <Badge variant="destructive" className="gap-1">
                        <Skull className="size-3" />
                        KEV
                      </Badge>
                    ) : null}
                    {a.source === "osv" ? <Badge variant="outline">OSV</Badge> : null}
                  </div>
                ) : null}
                <SheetTitle className="font-mono">{a?.id ?? id ?? "…"}</SheetTitle>
                <SheetDescription className="text-pretty">{a?.title}</SheetDescription>
              </SheetHeader>
              <SheetBody className="gap-5 p-5">
                {detail.isError ? (
                  <ErrorAlert>{describeError(detail.error)}</ErrorAlert>
                ) : !a ? (
                  <>
                    <Skeleton className="h-16 rounded-lg" />
                    <Skeleton className="h-44 rounded-lg" />
                  </>
                ) : (
                  <>
                    <KpiStrip
                      dense
                      className="sm:grid-cols-4"
                      items={[
                        { label: "CVSS", value: a.cvss ? a.cvss.toFixed(1) : "—" },
                        { label: "EPSS", value: epssText(a.intel.epss) },
                        {
                          label: "KEV",
                          value: (
                            <span className={cn(a.intel.kev && "text-destructive-fg")}>
                              {a.intel.kev
                                ? a.intel.kev_added
                                  ? formatDay(a.intel.kev_added)
                                  : t("common.yes")
                                : t("common.no")}
                            </span>
                          ),
                        },
                        {
                          label: t("vulns.published"),
                          value: a.published ? formatRelative(a.published) : "—",
                        },
                      ]}
                    />
                    {a.intel.kev_ransomware ? (
                      <span className="text-destructive-fg -mt-3 text-xs">
                        {t("vulns.ransomware")}
                      </span>
                    ) : null}
                    {a.description ? (
                      <div className="flex flex-col gap-2">
                        {descriptionBlocks(a.description).map((block, i) => (
                          <p key={i} className="text-sm whitespace-pre-line text-pretty">
                            {block}
                          </p>
                        ))}
                      </div>
                    ) : null}
                    {a.cvss_vector ? (
                      <code className="text-muted-foreground font-mono text-xs break-all">
                        {a.cvss_vector}
                      </code>
                    ) : null}
                    <div className="flex flex-col gap-2">
                      <div className="flex items-center justify-between gap-3">
                        <span className="text-sm font-semibold">{t("vulns.affected")}</span>
                        <Button
                          variant="outline"
                          onClick={() => {
                            ignore();
                          }}
                        >
                          <EyeOff />
                          {t("vulns.ignoreAll")}
                        </Button>
                      </div>
                      {groups.map((g) => (
                        <div key={g.id} className="flex flex-col overflow-hidden rounded-lg border">
                          <div className="bg-muted/40 flex items-center gap-2 border-b px-3 py-2 text-xs">
                            <Dynamic
                              is={targetIcons[g.kind]}
                              className="text-muted-foreground size-3.5 shrink-0"
                            />
                            <span className="truncate font-medium">{g.name}</span>
                            {g.sites.length ? (
                              <span className="text-muted-foreground truncate text-xs">
                                {"· "}
                                {g.sites.join(", ")}
                              </span>
                            ) : null}
                          </div>
                          {g.items.map((f) => (
                            <div
                              key={f.finding_id}
                              className="flex items-center gap-3 border-b px-3 py-2 last:border-b-0"
                            >
                              <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                                <span className="flex flex-wrap items-baseline gap-x-2 text-xs">
                                  <span className="font-mono text-xs font-medium break-all">
                                    {f.pkg}
                                  </span>
                                  <span className="text-muted-foreground font-mono text-xs">
                                    {f.version}
                                    {f.fixed_version ? (
                                      <>
                                        {" → "}
                                        {f.fixed_version}
                                      </>
                                    ) : null}
                                  </span>
                                </span>
                                <span className="text-muted-foreground flex flex-wrap gap-x-2 text-xs">
                                  <span>{f.ecosystem}</span>
                                  <span
                                    className={cn(f.role === "runtime" ? "text-foreground" : "")}
                                  >
                                    {t(`vulns.role.${f.role}`)}
                                  </span>
                                  {f.dev ? (
                                    <span className="text-foreground">{t("vulns.dev")}</span>
                                  ) : null}
                                  <span>
                                    {f.direct ? t("vulns.direct") : t("vulns.transitive")}
                                  </span>
                                  {f.pkg_path ? (
                                    <span title={f.pkg_path} className="truncate font-mono">
                                      {f.pkg_path}
                                    </span>
                                  ) : null}
                                </span>
                              </div>
                              <span
                                className={cn([
                                  "shrink-0 text-xs whitespace-nowrap",
                                  statusTone[f.status],
                                ])}
                              >
                                {t(`vulns.status.${f.status}`)}
                              </span>
                              {f.status === "open" ? (
                                <Button
                                  variant="ghost"
                                  size="icon-sm"
                                  title={t("vulns.ignoreHere")}
                                  onClick={() => {
                                    ignore(f);
                                  }}
                                  className="shrink-0"
                                >
                                  <EyeOff />
                                </Button>
                              ) : null}
                            </div>
                          ))}
                        </div>
                      ))}
                    </div>
                    {a.url ? (
                      <a
                        href={a.url}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="text-muted-foreground hover:text-foreground flex items-start gap-1.5 text-xs break-all"
                      >
                        <ExternalLink className="mt-0.5 size-3 shrink-0" />
                        {a.url}
                      </a>
                    ) : null}
                  </>
                )}
              </SheetBody>
            </>
          )}
        </SheetContent>
      </Sheet>
    </>
  );
}
