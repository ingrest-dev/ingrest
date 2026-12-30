import { useTranslation } from "react-i18next";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { Ban, Info, Pencil } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { deleteToken, type TokenItem } from "@/api/gen";
import { scopeTone } from "@/components/api/scopes";
import { useSourcesSummary } from "@/components/api/sources";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  ActionsTrigger,
} from "@/components/kit/dropdown-menu";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { daysUntil, formatDate, formatRelative } from "@/composables/datetime";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { queries } from "@/queries";
import SkeletonRows from "@/components/SkeletonRows";

type Props = { onEdit?: (token: TokenItem) => void };
export default function ApiTokens({ onEdit }: Props) {
  const STALE_DAYS = 90;
  const { t } = useTranslation();
  const qc = useQueryClient();
  const list = useQuery(queries.tokens());
  const items = list.data ?? [];
  const summary = useSourcesSummary();
  const [toRevoke, setToRevoke] = useState<TokenItem | null>(null);
  const [busy, setBusy] = useState(false);
  function stale(tk: TokenItem) {
    const ref = tk.last_used_at ?? tk.created_at;
    return (Date.now() - Date.parse(ref)) / 86_400_000 > STALE_DAYS;
  }
  const staleCount = items.filter(stale).length;
  function expiry(tk: TokenItem) {
    if (!tk.expires_at)
      return {
        text: t("apiPage.token.never"),
        tone: "text-warning-fg",
      };
    const days = daysUntil(tk.expires_at) ?? 0;
    return {
      text: formatRelative(tk.expires_at),
      tone: days < 7 ? "text-warning-fg" : "text-muted-foreground",
    };
  }
  async function revoke() {
    const tk = toRevoke;
    if (!tk) return;
    setBusy(true);
    try {
      await withSudo(() =>
        deleteToken({
          path: {
            id: tk.id,
          },
        }),
      );
      setToRevoke(null);
      notifySuccess(
        t("apiPage.tokens.revoked", {
          name: tk.name,
        }),
      );
      await qc.invalidateQueries({
        queryKey: ["tokens"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      {list.isPending ? (
        <SkeletonRows className="p-4" row="h-9" />
      ) : list.isError ? (
        <ErrorAlert className="m-4 w-auto">{describeError(list.error)}</ErrorAlert>
      ) : (
        <>
          <Table className="min-w-[720px]">
            <TableHeader>
              <TableRow>
                <TableHead className="pl-4">{t("apiPage.tokens.token")}</TableHead>
                <TableHead>{t("apiPage.token.scopes")}</TableHead>
                <TableHead>{t("apiPage.tokens.used")}</TableHead>
                <TableHead>{t("apiPage.token.expires")}</TableHead>
                <TableHead className="w-12" />
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((tk) => (
                <TableRow
                  key={tk.id}
                  onActivate={() => {
                    onEdit?.(tk);
                  }}
                  className="cursor-pointer"
                >
                  <TableCell className="pl-4">
                    <div className="flex flex-col gap-0.5">
                      <span className="flex items-center gap-2 font-medium">
                        {tk.name}
                        {tk.app ? (
                          <Badge variant="muted">{t(`apiPage.pair.platforms.${tk.app}`)}</Badge>
                        ) : null}
                      </span>
                      <span className="text-muted-foreground font-mono text-xs">
                        {tk.prefix}
                        ••••••••
                      </span>
                    </div>
                  </TableCell>
                  <TableCell className="max-w-[300px] whitespace-normal">
                    <div className="flex flex-wrap gap-1">
                      {tk.scopes.map((s) => (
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
                    {tk.sources.length || tk.blocked_sources.length ? (
                      <div className="text-muted-foreground mt-1 truncate font-mono text-xs">
                        {summary(tk.sources, tk.blocked_sources)}
                      </div>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col gap-0.5">
                      <span
                        title={formatDate(tk.last_used_at)}
                        className={cn(["text-xs", stale(tk) && "text-warning-fg"])}
                      >
                        {tk.last_used_at
                          ? formatRelative(tk.last_used_at)
                          : t("apiPage.tokens.unused")}
                      </span>
                      {tk.last_used_ip ? (
                        <span className="text-muted-foreground font-mono text-xs">
                          {tk.last_used_ip}
                        </span>
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell
                    title={tk.expires_at ? formatDate(tk.expires_at) : undefined}
                    className={cn(["text-xs", expiry(tk).tone])}
                  >
                    {expiry(tk).text}
                  </TableCell>
                  <TableCell
                    onClick={(e) => {
                      e.stopPropagation();
                    }}
                    className="pr-4 text-right"
                  >
                    <DropdownMenu>
                      <ActionsTrigger />
                      <DropdownMenuContent align="end">
                        <DropdownMenuItem
                          onClick={() => {
                            onEdit?.(tk);
                          }}
                        >
                          <Pencil />
                          {t("common.edit")}
                        </DropdownMenuItem>
                        <DropdownMenuSeparator />
                        <DropdownMenuItem
                          variant="destructive"
                          onClick={() => {
                            setToRevoke(tk);
                          }}
                        >
                          <Ban />
                          {t("apiPage.tokens.revoke")}
                        </DropdownMenuItem>
                      </DropdownMenuContent>
                    </DropdownMenu>
                  </TableCell>
                </TableRow>
              ))}
              {!items.length ? (
                <TableRow className="hover:bg-transparent">
                  <TableCell colSpan={5} className="p-0">
                    <EmptyRow>{t("apiPage.tokens.empty")}</EmptyRow>
                  </TableCell>
                </TableRow>
              ) : null}
            </TableBody>
          </Table>
          {staleCount ? (
            <div className="text-muted-foreground flex items-start gap-1.5 border-t px-4 py-3 text-sm">
              <Info className="mt-0.5 size-3 shrink-0" />
              {t("apiPage.tokens.stale", { count: staleCount, days: STALE_DAYS })}
            </div>
          ) : null}
        </>
      )}
      <ConfirmDialog
        open={!!toRevoke}
        busy={busy}
        icon={Ban}
        title={t("apiPage.tokens.revokeTitle")}
        message={t("apiPage.tokens.revokeConfirm", {
          name: toRevoke?.name ?? "",
        })}
        action={t("apiPage.tokens.revoke")}
        onOpenChange={(v: boolean) => {
          if (!v) setToRevoke(null);
        }}
        onConfirm={revoke}
      />
    </>
  );
}
