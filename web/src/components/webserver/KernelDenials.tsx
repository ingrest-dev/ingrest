import { useQuery } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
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
import { TextButton, TextLink } from "@/components/kit/text-button";
import { formatDate, formatRelative } from "@/composables/datetime";
import { copyText, describeError } from "@/composables/feedback";
import { queries } from "@/queries";

type Props = { site?: string; reading: boolean };

export default function KernelDenials({ site, reading }: Props) {
  const { t } = useTranslation();
  const denials = useQuery({ ...queries.webServerKernelDenials(site), enabled: reading });
  const sites = useQuery({ ...queries.sites(), enabled: !site && reading });
  const siteId = (name: string) => sites.data?.find((s) => s.name === name)?.id;
  const items = denials.data ?? [];
  return (
    <ListCard
      title={
        denials.data
          ? t("webserver.kernel.denials.titleCount", { count: items.length })
          : t("webserver.kernel.denials.title")
      }
      description={t("webserver.kernel.denials.hint")}
    >
      {!reading ? (
        <EmptyRow>{t("webserver.kernel.denials.notReading")}</EmptyRow>
      ) : denials.isPending ? (
        <SkeletonRows className="p-4" />
      ) : denials.isError ? (
        <ErrorAlert className="m-4">{describeError(denials.error)}</ErrorAlert>
      ) : !items.length ? (
        <EmptyRow>{t("webserver.kernel.denials.empty")}</EmptyRow>
      ) : (
        <Table>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead>{t("webserver.kernel.denials.cols.path")}</TableHead>
              <TableHead className="w-32">{t("webserver.kernel.denials.cols.access")}</TableHead>
              <TableHead className="w-16 text-right">
                {t("webserver.kernel.denials.cols.count")}
              </TableHead>
              <TableHead className="hidden w-32 sm:table-cell">
                {t("webserver.kernel.denials.cols.last")}
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {items.map((d) => {
              const id = d.site ? siteId(d.site) : undefined;
              return (
                <TableRow key={`${d.operation}\u0000${d.mask}\u0000${d.path}`}>
                  <TableCell className="w-full max-w-0 whitespace-normal">
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <TextButton
                        className="text-foreground font-mono break-all"
                        title={t("common.copy")}
                        onClick={() => {
                          void copyText(d.path);
                        }}
                      >
                        {d.path}
                      </TextButton>
                      {!site &&
                        d.site &&
                        (id ? (
                          <TextLink muted to={`/sites/${id}#files`}>
                            {d.site}
                          </TextLink>
                        ) : (
                          <span className="text-muted-foreground">{d.site}</span>
                        ))}
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col items-start gap-0.5">
                      <Badge variant="outline" className="font-mono">
                        {d.operation} {d.mask}
                      </Badge>
                      <span className="text-muted-foreground">
                        {t(
                          d.profile.endsWith("-worker")
                            ? "webserver.kernel.denials.worker"
                            : "webserver.kernel.denials.master",
                        )}
                      </span>
                    </div>
                  </TableCell>
                  <TableCell className="text-right tabular-nums">{d.count}</TableCell>
                  <TableCell
                    title={formatDate(d.last)}
                    className="text-muted-foreground hidden whitespace-nowrap sm:table-cell"
                  >
                    {formatRelative(d.last)}
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}
    </ListCard>
  );
}
