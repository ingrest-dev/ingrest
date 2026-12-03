import { useTranslation } from "react-i18next";
import { useState } from "react";
import FormActions from "@/components/FormActions";
import { useImmer } from "use-immer";
import { Package, Pencil, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createRegistry,
  deleteRegistry,
  listRegistries,
  updateRegistry,
  type RegistryItem,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";

type Props = Record<string, never>;
export default function SettingsRegistries(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const list = useQuery({
    queryKey: ["registries"],
    queryFn: async () => (await listRegistries()).data.items,
  });
  const [busy, setBusy] = useState("");
  const [add, updateAdd] = useImmer({
    host: "",
    username: "",
    password: "",
  });
  const [addErrors, setAddErrors] = useState<Record<string, string>>({});
  const [editing, setEditing] = useState<RegistryItem | null>(null);
  const [shown, setShown] = useState<RegistryItem | null>(null);
  if (editing && editing !== shown) setShown(editing);
  const [form, updateForm] = useImmer({
    name: "",
    host: "",
    username: "",
    password: "",
    clear: false,
  });
  const [formErrors, setFormErrors] = useState<Record<string, string>>({});
  const [toDelete, setToDelete] = useState<RegistryItem | null>(null);
  async function refresh() {
    await qc.invalidateQueries({
      queryKey: ["registries"],
    });
  }
  function errorsOf(err: unknown) {
    const fe = fieldErrors(err);
    return Object.keys(fe.fields).length
      ? fe.fields
      : {
          form: fe.message,
        };
  }
  async function create() {
    setBusy("add");
    setAddErrors({});
    const host = add.host.trim().toLowerCase();
    try {
      await createRegistry({
        body: {
          name: host,
          host,
          username: add.username.trim() || undefined,
          password: add.password || undefined,
        },
      });
      notifySuccess(
        t("settings.registries.added", {
          host,
        }),
      );
      updateAdd((d) => {
        Object.assign(d, {
          host: "",
          username: "",
          password: "",
        });
      });
      await refresh();
    } catch (err) {
      setAddErrors(errorsOf(err));
    } finally {
      setBusy("");
    }
  }
  function openEdit(r: RegistryItem) {
    setEditing(r);
    updateForm((d) => {
      Object.assign(d, {
        name: r.name,
        host: r.host,
        username: r.username ?? "",
        password: "",
        clear: false,
      });
    });
    setFormErrors({});
  }
  async function save() {
    const r = editing;
    if (!r) return;
    setBusy("edit");
    setFormErrors({});
    try {
      await updateRegistry({
        path: {
          id: r.id,
        },
        body: {
          name: form.name.trim(),
          host: form.host.trim(),
          username: form.username.trim() || undefined,
          password: form.clear ? "" : form.password || undefined,
        },
      });
      notifySuccess(t("common.saved"));
      setEditing(null);
      await refresh();
    } catch (err) {
      setFormErrors(errorsOf(err));
    } finally {
      setBusy("");
    }
  }
  async function remove() {
    const r = toDelete;
    if (!r) return;
    setBusy("delete");
    try {
      await deleteRegistry({
        path: {
          id: r.id,
        },
      });
      notifySuccess(t("common.deleted"));
      setToDelete(null);
      await refresh();
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      <ListCard title={t("settings.registries.title")} description={t("settings.registries.hint")}>
        {list.isPending ? (
          <div className="p-4">
            <Skeleton className="h-9.25 rounded-lg" />
          </div>
        ) : list.isError ? (
          <ErrorAlert className="m-4 w-auto">{describeError(list.error)}</ErrorAlert>
        ) : (
          <div className="divide-y">
            {list.data.map((r) => (
              <div key={r.id} className="flex items-center gap-2.5 px-4 py-2.5">
                <Package className="size-4 shrink-0" />
                <div className="flex min-w-0 flex-1 flex-col gap-px">
                  <span className="truncate font-mono text-xs">{r.host}</span>
                  <span className="text-muted-foreground truncate text-xs">
                    {[
                      r.name !== r.host ? r.name : "",
                      r.username || t("settings.registries.anonymous"),
                    ]
                      .filter(Boolean)
                      .join(" · ")}
                  </span>
                </div>
                <Badge variant="secondary" className="hidden shrink-0 sm:inline-flex">
                  {r.has_password
                    ? t("settings.registries.withToken")
                    : t("settings.registries.noToken")}
                </Badge>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={t("common.edit")}
                  onClick={() => {
                    openEdit(r);
                  }}
                >
                  <Pencil />
                </Button>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={t("common.delete")}
                  onClick={() => {
                    setToDelete(r);
                  }}
                >
                  <Trash2 />
                </Button>
              </div>
            ))}
            {!list.data?.length ? <EmptyRow>{t("settings.registries.empty")}</EmptyRow> : null}
          </div>
        )}
        <form
          onSubmit={(e) => {
            e.preventDefault();
            void create();
          }}
          className="flex flex-col gap-2 border-t px-4 py-3"
        >
          <div className="grid gap-2 sm:grid-cols-[minmax(0,1.4fr)_minmax(0,1fr)_minmax(0,1fr)_auto]">
            <Input
              className="font-mono"
              value={add.host}
              onChange={(e) =>
                updateAdd((d) => {
                  d.host = e.target.value;
                })
              }
              required
              maxLength={260}
              placeholder="registry.example.com"
              aria-invalid={!!addErrors.host}
              aria-label={t("settings.registries.host")}
            />
            <Input
              value={add.username}
              onChange={(e) =>
                updateAdd((d) => {
                  d.username = e.target.value;
                })
              }
              maxLength={256}
              autoComplete="off"
              placeholder={t("settings.registries.login")}
              aria-label={t("settings.registries.login")}
            />
            <Input
              value={add.password}
              onChange={(e) =>
                updateAdd((d) => {
                  d.password = e.target.value;
                })
              }
              type="password"
              autoComplete="new-password"
              placeholder={t("settings.registries.token")}
              aria-label={t("settings.registries.token")}
            />
            <Button type="submit" variant="outline" disabled={busy === "add"}>
              {busy === "add" ? <Spinner /> : null}
              {t("settings.registries.add")}
            </Button>
          </div>
          {Object.entries(addErrors).map(([k, m]) => (
            <FieldError key={k} className="text-sm">
              {m}
            </FieldError>
          ))}
        </form>
      </ListCard>
      <Sheet
        open={!!editing}
        onOpenChange={(v) => {
          if (!v) setEditing(null);
        }}
      >
        <SheetContent>
          <SheetHeader>
            <SheetTitle>{t("settings.registries.editTitle")}</SheetTitle>
            <SheetDescription className="font-mono">{shown?.host}</SheetDescription>
          </SheetHeader>
          <SheetBody className="p-5">
            <form
              id="settings-registry"
              onSubmit={(e) => {
                e.preventDefault();
                void save();
              }}
            >
              <FieldGroup className="gap-4">
                <Field data-invalid={!!formErrors.name || undefined}>
                  <FieldLabel htmlFor="reg-name">{t("common.name")}</FieldLabel>
                  <Input
                    id="reg-name"
                    value={form.name}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.name = e.target.value;
                      })
                    }
                    required
                    maxLength={64}
                  />
                  {formErrors.name ? <FieldError>{formErrors.name}</FieldError> : null}
                </Field>
                <Field data-invalid={!!formErrors.host || undefined}>
                  <FieldLabel htmlFor="reg-host">{t("settings.registries.host")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="reg-host"
                    value={form.host}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.host = e.target.value;
                      })
                    }
                    required
                    maxLength={260}
                  />
                  {formErrors.host ? <FieldError>{formErrors.host}</FieldError> : null}
                </Field>
                <Field>
                  <FieldLabel htmlFor="reg-user">{t("settings.registries.loginLabel")}</FieldLabel>
                  <Input
                    id="reg-user"
                    value={form.username}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.username = e.target.value;
                      })
                    }
                    maxLength={256}
                    autoComplete="off"
                  />
                </Field>
                <Field>
                  <FieldLabel htmlFor="reg-pass">{t("settings.registries.tokenLabel")}</FieldLabel>
                  <Input
                    id="reg-pass"
                    value={form.password}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.password = e.target.value;
                      })
                    }
                    type="password"
                    autoComplete="new-password"
                    disabled={form.clear}
                  />
                  <FieldDescription>{t("settings.registries.tokenKeep")}</FieldDescription>
                </Field>
                {shown?.has_password ? (
                  <Field orientation="horizontal">
                    <Checkbox
                      id="reg-clear"
                      checked={form.clear}
                      onCheckedChange={(v) =>
                        updateForm((d) => {
                          d.clear = v === true;
                        })
                      }
                    />
                    <FieldLabel htmlFor="reg-clear" className="font-normal">
                      {t("settings.registries.tokenClear")}
                    </FieldLabel>
                  </Field>
                ) : null}
                {formErrors.form ? <FieldError>{formErrors.form}</FieldError> : null}
              </FieldGroup>
            </form>
          </SheetBody>
          <SheetFooter>
            <FormActions
              form="settings-registry"
              busy={busy === "edit"}
              onCancel={() => setEditing(null)}
            >
              {t("common.save")}
            </FormActions>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={!!toDelete}
        busy={busy === "delete"}
        title={t("settings.registries.deleteTitle")}
        message={t("settings.registries.deleteConfirm", {
          host: toDelete?.host ?? "",
        })}
        action={t("common.delete")}
        onOpenChange={(v) => {
          if (!v) setToDelete(null);
        }}
        onConfirm={remove}
      />
    </>
  );
}
