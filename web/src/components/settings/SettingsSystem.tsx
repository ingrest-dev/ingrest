import { useTranslation } from "react-i18next";
import { Fragment, useState } from "react";
import { Pencil } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { formatBytes } from "@/components/containers/ctr";
import FormSection from "@/components/FormSection";
import { TextButton } from "@/components/kit/text-button";
import ExternalAddressSheet from "./ExternalAddressSheet";
import HostnameSheet from "./HostnameSheet";
import { Skeleton } from "@/components/ui/skeleton";
import { formatDate, formatRelative } from "@/composables/datetime";
import { useExternalAddress } from "@/composables/externalAddress";
import { useCurrentNode } from "@/composables/node";
import { queries } from "@/queries";

type Props = Record<string, never>;
export default function SettingsSystem(_props: Props) {
  const { t } = useTranslation();
  const system = useQuery(queries.panelSystem());
  const node = useCurrentNode();
  const [renaming, setRenaming] = useState(false);
  const external = useExternalAddress();
  const [addressing, setAddressing] = useState(false);
  const hostname = node.data?.host.hostname ?? "";
  const webServer = useQuery({
    ...queries.webServer(),
    staleTime: 60_000,
  });
  const rows = (() => {
    const s = system.data;
    if (!s) return [];
    const h = node.data?.host;
    const out: {
      k: string;
      v: string;
      title?: string;
    }[] = [
      {
        k: "Ingrest",
        v: `${s.version} · ${s.go}`,
      },
    ];
    if (h)
      out.push({
        k: t("settings.system.os"),
        v: `${h.platform} ${h.version} · kernel ${h.kernel} · ${h.arch}`,
      });
    const a = webServer.data;
    if (a?.version)
      out.push({
        k: "nginx",
        v: `${a.version}${a.runtime ? ` · ${a.runtime}` : ""}`,
      });
    out.push({
      k: t("settings.system.started"),
      v: formatRelative(s.started_at),
      title: formatDate(s.started_at),
    });
    out.push({
      k: t("settings.system.data"),
      v: `${s.data_dir} · ${formatBytes(s.data_bytes)}`,
    });
    out.push({
      k: t("settings.system.db"),
      v: formatBytes(s.db_bytes),
    });
    out.push({
      k: t("settings.system.config"),
      v: s.config,
    });
    out.push({
      k: t("settings.system.binary"),
      v: `${s.binary}${s.systemd ? " · systemd" : ""}`,
    });
    return out;
  })();
  return (
    <FormSection title={t("settings.system.title")}>
      {system.isPending ? (
        <Skeleton className="h-40" />
      ) : (
        <dl className="grid grid-cols-[minmax(110px,auto)_1fr] gap-x-6 gap-y-2 text-xs">
          {hostname ? (
            <>
              <dt className="text-muted-foreground self-center">{t("settings.hostname.label")}</dt>
              <dd className="flex min-w-0 items-center gap-1">
                <span title={hostname} className="truncate font-mono text-xs leading-5">
                  {hostname}
                </span>
                <TextButton
                  muted
                  aria-label={t("settings.hostname.change")}
                  onClick={() => {
                    setRenaming(true);
                  }}
                >
                  <Pencil />
                  {t("settings.hostname.edit")}
                </TextButton>
              </dd>
            </>
          ) : null}
          {external.view ? (
            <>
              <dt className="text-muted-foreground self-center">{t("settings.external.label")}</dt>
              <dd className="flex min-w-0 items-center gap-1">
                <span className="truncate font-mono text-xs leading-5">
                  {external.view.address ||
                    (external.view.behind_nat
                      ? t("settings.external.unset")
                      : external.view.interface_address || t("settings.external.unset"))}
                </span>
                <TextButton
                  muted
                  aria-label={t("settings.external.change")}
                  onClick={() => {
                    setAddressing(true);
                  }}
                >
                  <Pencil />
                  {t("settings.external.edit")}
                </TextButton>
              </dd>
            </>
          ) : null}
          {rows.map((r) => (
            <Fragment key={r.k}>
              <dt className="text-muted-foreground">{r.k}</dt>
              <dd title={r.title ?? r.v} className="min-w-0 truncate font-mono text-xs leading-5">
                {r.v}
              </dd>
            </Fragment>
          ))}
        </dl>
      )}
      <HostnameSheet current={hostname} open={renaming} onOpenChange={setRenaming} />
      <ExternalAddressSheet {...external} open={addressing} onOpenChange={setAddressing} />
    </FormSection>
  );
}
