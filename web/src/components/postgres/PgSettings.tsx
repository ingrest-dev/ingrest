import { useTranslation } from "react-i18next";
import { useState, type ReactNode } from "react";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import { ArrowLeft, ArrowRight, SlidersHorizontal, WandSparkles } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { applyPgSettings, getPgSettings, type PgInstance, type PgSetting } from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import ListCard from "@/components/ListCard";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { SheetFooter } from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import {
  Empty,
  EmptyDescription,
  EmptyHeader,
  EmptyMedia,
  EmptyTitle,
} from "@/components/ui/empty";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { describeError, fieldErrors, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { formatBytes } from "./pg";
import { useViewFocus } from "@/composables/viewFocus";

type Props = {
  instance: PgInstance;
  children?: ReactNode;
};
export default function PgSettings({ instance, children }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const id = instance.id;
  const online = instance.state === "running";
  const query = useQuery({
    queryKey: ["pg-settings", id],
    queryFn: async () =>
      (
        await getPgSettings({
          path: {
            id: id,
          },
        })
      ).data,
    enabled: online,
  });
  const items = query.data?.items ?? [];
  const changes = items.filter((s) => s.differs && s.recommended && !s.pending_restart);
  const [busy, setBusy] = useState("");
  const [confirmApply, setConfirmApply] = useState(false);
  const [applyError, setApplyError] = useState("");
  async function apply(values: Record<string, string>) {
    const { data } = await withSudo(() =>
      applyPgSettings({
        path: {
          id: id,
        },
        body: {
          values,
        },
      }),
    );
    await qc.invalidateQueries({
      queryKey: ["pg-settings", id],
    });
    await qc.invalidateQueries({
      queryKey: ["postgres"],
    });
    notifySuccess(
      data.restart.length
        ? t("postgres.settings.appliedRestart", {
            names: data.restart.join(", "),
          })
        : t("postgres.settings.applied"),
    );
  }
  async function applyRecommended() {
    setBusy("apply");
    setApplyError("");
    try {
      await apply(Object.fromEntries(changes.map((s) => [s.name, s.recommended!])));
      setConfirmApply(false);
    } catch (err) {
      setApplyError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  const [edit, updateEdit] = useImmer({
    open: false,
    setting: null as PgSetting | null,
    value: "",
    error: "",
    busy: false,
  });
  const viewFocus = useViewFocus<HTMLFormElement>(edit.open);
  function openEdit(s: PgSetting) {
    updateEdit({
      open: true,
      setting: s,
      value: s.current,
      error: "",
      busy: false,
    });
  }
  async function saveEdit(reset = false) {
    const s = edit.setting;
    if (!s) return;
    updateEdit((d) => {
      d.busy = true;
      d.error = "";
    });
    try {
      await apply({
        [s.name]: reset ? "DEFAULT" : edit.value.trim(),
      });
      updateEdit((d) => {
        d.open = false;
      });
    } catch (err) {
      const fe = fieldErrors(err);
      updateEdit((d) => {
        d.error = Object.values(fe.fields)[0] ?? fe.message;
      });
    } finally {
      updateEdit((d) => {
        d.busy = false;
      });
    }
  }
  function closeEdit() {
    updateEdit((d) => {
      d.open = false;
    });
  }
  if (edit.open && edit.setting)
    return (
      <>
        <SheetBody className="gap-5 p-5">
          {children}
          <div className="flex flex-col gap-1">
            <h3 className="font-mono font-medium">{edit.setting.name}</h3>
            <p className="text-muted-foreground text-sm">{edit.setting.description}</p>
          </div>
          <form
            ref={viewFocus}
            id="pg-setting"
            onSubmit={(e) => {
              e.preventDefault();
              void saveEdit();
            }}
          >
            <Field data-invalid={!!edit.error}>
              <FieldLabel htmlFor="pg-setting-value">{t("postgres.settings.value")}</FieldLabel>
              <Input
                className="font-mono"
                id="pg-setting-value"
                value={edit.value}
                onChange={(e) =>
                  updateEdit((d) => {
                    d.value = e.target.value;
                  })
                }
                autoComplete="off"
              />
              <FieldDescription>
                {edit.setting.recommended
                  ? t("postgres.settings.recommendedValue", {
                      v: edit.setting.recommended,
                    })
                  : ""}{" "}
                {edit.setting.restart ? t("postgres.settings.needsRestart") : ""}
              </FieldDescription>
              {edit.error ? <FieldError>{edit.error}</FieldError> : null}
            </Field>
          </form>
        </SheetBody>
        <SheetFooter>
          <Button variant="outline" disabled={edit.busy} onClick={closeEdit}>
            <ArrowLeft />
            {t("common.back")}
          </Button>
          <Button
            variant="ghost"
            className="mr-auto"
            disabled={edit.busy}
            onClick={() => {
              void saveEdit(true);
            }}
          >
            {t("postgres.settings.reset")}
          </Button>
          <Button type="submit" form="pg-setting" disabled={edit.busy || !edit.value.trim()}>
            {edit.busy ? <Spinner /> : null}
            {t("common.save")}
          </Button>
        </SheetFooter>
      </>
    );
  return (
    <SheetBody className="gap-4 p-5">
      {children}
      <div className="flex flex-col gap-4">
        {query.isError ? <ErrorAlert>{describeError(query.error)}</ErrorAlert> : null}
        {!online ? (
          <Empty className="border py-10">
            <EmptyHeader>
              <EmptyMedia variant="icon">
                <SlidersHorizontal />
              </EmptyMedia>
              <EmptyTitle>{t("postgres.offline")}</EmptyTitle>
              <EmptyDescription>{t("postgres.offlineHint")}</EmptyDescription>
            </EmptyHeader>
          </Empty>
        ) : (
          <>
            {query.isPending ? (
              <Skeleton className="h-80" />
            ) : (
              <ListCard
                title={t("postgres.settings.params")}
                action={
                  <Button
                    variant="outline"
                    disabled={!changes.length}
                    onClick={() => {
                      setConfirmApply(true);
                    }}
                  >
                    <WandSparkles />
                    {t("postgres.settings.applyRecommended")}
                  </Button>
                }
                description={
                  <>
                    {query.data?.memory
                      ? t("postgres.settings.basis", {
                          ram: formatBytes(query.data.memory),
                        })
                      : t("postgres.settings.basisExternal")}
                  </>
                }
              >
                <Table className="min-w-[620px]">
                  <TableHeader>
                    <TableRow className="hover:bg-transparent">
                      <TableHead className="pl-4">{t("postgres.settings.col.name")}</TableHead>
                      <TableHead>{t("postgres.settings.col.current")}</TableHead>
                      <TableHead>{t("postgres.settings.col.recommended")}</TableHead>
                      <TableHead className="pr-4">{t("postgres.settings.col.apply")}</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {items.map((s) => (
                      <TableRow
                        key={s.name}
                        onActivate={() => {
                          openEdit(s);
                        }}
                        className="cursor-pointer"
                      >
                        <TableCell className="max-w-[300px] pl-4">
                          <div className="flex min-w-0 flex-col gap-0.5">
                            <span className="font-mono font-medium">{s.name}</span>
                            <span
                              title={s.description}
                              className="text-muted-foreground truncate text-xs"
                            >
                              {s.description}
                            </span>
                          </div>
                        </TableCell>
                        <TableCell className="font-mono text-xs">{s.current}</TableCell>
                        <TableCell>
                          {s.recommended ? (
                            <span
                              className={cn([
                                "inline-flex items-center gap-1 font-mono text-xs",
                                s.differs ? "font-semibold" : "text-muted-foreground",
                              ])}
                            >
                              {s.differs ? <ArrowRight className="size-3" /> : null}
                              {s.recommended}
                            </span>
                          ) : (
                            <span className="text-muted-foreground/70">—</span>
                          )}
                        </TableCell>
                        <TableCell
                          className={cn([
                            "pr-4 text-xs",
                            s.pending_restart ? "text-warning-fg" : "text-muted-foreground",
                          ])}
                        >
                          {s.pending_restart
                            ? t("postgres.settings.waitsRestart")
                            : s.recommended && !s.differs
                              ? t("postgres.settings.matches")
                              : s.restart
                                ? t("postgres.settings.restart")
                                : t("postgres.settings.reload")}
                        </TableCell>
                      </TableRow>
                    ))}
                  </TableBody>
                </Table>
              </ListCard>
            )}
            <p className="text-muted-foreground px-1 text-sm">{t("postgres.settings.footnote")}</p>
          </>
        )}
      </div>
      <ConfirmDialog
        open={confirmApply}
        onOpenChange={setConfirmApply}
        destructive={false}
        title={t("postgres.settings.applyTitle")}
        message={changes.length ? t("postgres.settings.applyHint") : t("postgres.settings.nothing")}
        items={changes.map((s) => ({
          icon: ArrowRight,
          text: `${s.name}: ${s.current} → ${s.recommended}${s.restart ? ` (${t("postgres.settings.restart")})` : ""}`,
        }))}
        action={t("postgres.settings.apply")}
        busy={busy === "apply"}
        error={applyError}
        onConfirm={() => {
          if (changes.length) void applyRecommended();
          else setConfirmApply(false);
        }}
      />
    </SheetBody>
  );
}
