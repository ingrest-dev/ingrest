import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Info, Unplug } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { revokeOAuthGrant, type Grant } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import { scopeTone } from "@/components/api/scopes";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import SkeletonRows from "@/components/SkeletonRows";

type Props = Record<string, never>;
export default function OAuthGrants(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const list = useQuery(queries.oauthGrants());
  const [target, setTarget] = useState<Grant | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  async function revoke() {
    const grant = target;
    if (!grant) return;
    setBusy(true);
    setError("");
    try {
      await withSudo(() =>
        revokeOAuthGrant({
          path: {
            id: grant.id,
          },
        }),
      );
      notifySuccess(t("oauth.connections.revoked"));
      setTarget(null);
      await qc.invalidateQueries({
        queryKey: ["oauth-grants"],
      });
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      {list.isPending ? (
        <SkeletonRows count={2} className="p-4" row="h-9" />
      ) : list.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(list.error)}</ErrorAlert>
      ) : (
        <>
          <Table className="min-w-[640px]">
            <TableHeader>
              <TableRow>
                <TableHead className="pl-4">{t("oauth.connections.app")}</TableHead>
                <TableHead>{t("apiPage.token.scopes")}</TableHead>
                <TableHead>{t("oauth.connections.allowed")}</TableHead>
                <TableHead>{t("oauth.connections.renewed")}</TableHead>
                <TableHead className="w-12" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {list.data.map((g) => (
                <TableRow key={g.id}>
                  <TableCell className="pl-4 font-medium">{g.client_name}</TableCell>
                  <TableCell className="max-w-[300px] whitespace-normal">
                    <div className="flex flex-wrap gap-1">
                      {g.scopes.map((s) => (
                        <span
                          key={s}
                          className={cn([
                            "flex h-5 items-center rounded-sm px-1.5 font-mono text-xs",
                            scopeTone(s),
                          ])}
                        >
                          {s}
                        </span>
                      ))}
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col gap-0.5">
                      <span title={formatDate(g.created_at)} className="text-xs">
                        {formatRelative(g.created_at)}
                      </span>
                      <span className="text-muted-foreground text-xs">{g.actor}</span>
                    </div>
                  </TableCell>
                  <TableCell title={formatDate(g.refreshed_at)} className="text-muted-foreground">
                    {formatRelative(g.refreshed_at)}
                  </TableCell>
                  <TableCell className="pr-4 text-right">
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      title={t("oauth.connections.revoke")}
                      aria-label={t("oauth.connections.revoke")}
                      onClick={() => {
                        setTarget(g);
                      }}
                    >
                      <Unplug />
                    </Button>
                  </TableCell>
                </TableRow>
              ))}
              {!list.data?.length ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={5} className="p-0">
                    <EmptyRow>{t("oauth.connections.empty")}</EmptyRow>
                  </TableCell>
                </TableRow>
              ) : null}
            </TableBody>
          </Table>
          <div className="text-muted-foreground flex items-start gap-1.5 border-t px-4 py-3 text-sm">
            <Info className="mt-0.5 size-3 shrink-0" />
            {t("oauth.connections.hint")}
          </div>
        </>
      )}
      <ConfirmDialog
        open={!!target}
        icon={Unplug}
        title={t("oauth.connections.revokeTitle", {
          client: target?.client_name ?? "",
        })}
        message={t("oauth.connections.revokeHint")}
        action={t("oauth.connections.revoke")}
        busy={busy}
        error={error}
        onOpenChange={(v) => {
          if (!v) setTarget(null);
        }}
        onConfirm={revoke}
      />
    </>
  );
}
