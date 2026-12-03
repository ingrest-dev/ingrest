import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery } from "@tanstack/react-query";
import { ExternalLink } from "lucide-react";
import type { NoticeComponent } from "@/api/gen";
import EmptyRow from "@/components/EmptyRow";
import FormSection from "@/components/FormSection";
import ListCard from "@/components/ListCard";
import SearchInput from "@/components/SearchInput";
import SegmentedControl from "@/components/SegmentedControl";
import SkeletonRows from "@/components/SkeletonRows";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Skeleton } from "@/components/ui/skeleton";
import { describeError } from "@/composables/feedback";
import { useRoute, useRouter } from "@/lib/nav";
import { cn } from "@/lib/utils";
import { queries } from "@/queries";
import LicenseSheet from "./LicenseSheet";

type Kind = "go" | "web";

const idOf = (c: NoticeComponent) => `${c.name}@${c.version}`;

type Props = Record<string, never>;
export default function SettingsAbout(_props: Props) {
  const { t } = useTranslation();
  const route = useRoute();
  const router = useRouter();
  const system = useQuery(queries.panelSystem());
  const licenses = useQuery(queries.panelLicenses());
  const kind: Kind = route.query.kind === "web" ? "web" : "go";
  const [search, setSearch] = useState("");
  const l = licenses.data;
  const set = l?.[kind];
  const q = search.trim().toLowerCase();
  const items = (set?.components ?? []).filter(
    (c) => !q || c.name.toLowerCase().includes(q) || c.spdx.toLowerCase().includes(q),
  );
  const selectedId = typeof route.query.license === "string" ? route.query.license : "";
  const selected = set?.components.find((c) => idOf(c) === selectedId) ?? null;
  const [shown, setShown] = useState<{
    c: NoticeComponent;
    texts: Record<string, string>;
  } | null>(null);
  if (selected && set && selected !== shown?.c) setShown({ c: selected, texts: set.texts });
  const facts = [
    system.data && {
      k: t("settings.about.version"),
      v: `${system.data.version} · ${system.data.go}`,
    },
    l && { k: t("settings.about.license"), v: l.license },
  ].filter((f) => !!f);
  return (
    <div className="flex flex-col gap-6">
      <FormSection title={t("settings.about.title")}>
        {system.isPending || licenses.isPending ? (
          <SkeletonRows count={3} row="h-5" />
        ) : (
          <div className="flex flex-col gap-3">
            {system.isError ? <ErrorAlert>{describeError(system.error)}</ErrorAlert> : null}
            <dl className="grid grid-cols-[minmax(110px,auto)_1fr] gap-x-6 gap-y-2 text-xs">
              {facts.map((f) => (
                <div key={f.k} className="contents">
                  <dt className="text-muted-foreground">{f.k}</dt>
                  <dd className="min-w-0 font-mono leading-5 break-all">{f.v}</dd>
                </div>
              ))}
              {l ? (
                <>
                  <dt className="text-muted-foreground">{t("settings.about.source")}</dt>
                  <dd className="min-w-0 leading-5">
                    <a
                      href={l.source}
                      target="_blank"
                      rel="noopener noreferrer"
                      className="text-muted-foreground hover:text-foreground inline-flex items-center gap-1.5 font-mono text-xs break-all"
                    >
                      {l.source}
                      <ExternalLink className="size-3 shrink-0" />
                    </a>
                  </dd>
                </>
              ) : null}
            </dl>
          </div>
        )}
      </FormSection>
      <ListCard
        title={t("settings.about.components")}
        description={t("settings.about.hint")}
        action={
          <div className="flex flex-wrap items-center gap-2">
            <SegmentedControl
              value={kind}
              onValueChange={(v) => {
                void router.patch({ kind: v === "web" ? "web" : undefined, license: undefined });
              }}
              options={[
                { value: "go", label: t("settings.about.go"), count: l?.go.components.length },
                { value: "web", label: t("settings.about.web"), count: l?.web.components.length },
              ]}
            />
            <SearchInput
              className="w-full sm:w-[240px]"
              value={search}
              onValueChange={setSearch}
              placeholder={t("settings.about.search")}
              aria-label={t("settings.about.search")}
            />
          </div>
        }
      >
        {licenses.isError ? (
          <ErrorAlert className="m-4 w-auto">{describeError(licenses.error)}</ErrorAlert>
        ) : (
          <Table className="min-w-[520px]">
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead className="pl-4">{t("settings.about.col.name")}</TableHead>
                <TableHead>{t("settings.about.col.version")}</TableHead>
                <TableHead className="pr-4">{t("settings.about.col.license")}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {licenses.isPending ? (
                [1, 2, 3].map((i) => (
                  <TableRow key={i}>
                    <TableCell colSpan={3}>
                      <Skeleton className="h-9" />
                    </TableCell>
                  </TableRow>
                ))
              ) : !items.length ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={3} className="p-0">
                    <EmptyRow>
                      {q ? t("settings.about.emptyFilter") : t("settings.about.empty")}
                    </EmptyRow>
                  </TableCell>
                </TableRow>
              ) : (
                items.map((c) => (
                  <TableRow
                    key={idOf(c)}
                    onActivate={() => {
                      void router.patch({ license: idOf(c) });
                    }}
                    className={cn("cursor-pointer", idOf(c) === selectedId && "bg-muted/50")}
                  >
                    <TableCell className="max-w-[320px] pl-4">
                      <span className="block truncate font-mono" title={c.name}>
                        {c.name}
                      </span>
                    </TableCell>
                    <TableCell className="text-muted-foreground font-mono">{c.version}</TableCell>
                    <TableCell className="pr-4">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <Badge variant="outline" className="font-mono">
                          {c.spdx}
                        </Badge>
                        {c.notice ? (
                          <Badge variant="secondary">{t("settings.about.notice")}</Badge>
                        ) : null}
                      </div>
                    </TableCell>
                  </TableRow>
                ))
              )}
            </TableBody>
          </Table>
        )}
      </ListCard>
      <LicenseSheet
        component={shown?.c ?? null}
        texts={shown?.texts}
        open={!!selected}
        onOpenChange={(v) => {
          if (!v) void router.patch({ license: undefined });
        }}
      />
    </div>
  );
}
