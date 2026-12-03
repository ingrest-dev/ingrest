import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { Dynamic } from "@/lib/dynamic";
import { FolderGit2, HardDrive, Package, Pencil, Plus, RefreshCw, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  createLibraryCatalog,
  deleteLibraryCatalog,
  listLibraryCatalogs,
  syncLibraryCatalog,
  updateLibraryCatalog,
  type LibraryCatalog,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Item,
  ItemActions,
  ItemContent,
  ItemDescription,
  ItemMedia,
  ItemTitle,
} from "@/components/ui/item";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Textarea } from "@/components/ui/textarea";
import { formatRelative } from "@/composables/datetime";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { useViewFocus } from "@/composables/viewFocus";

type Props = { open?: boolean; onOpenChange?: (value: boolean) => void };
export default function CatalogsSheet({ open = false, onOpenChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const list = useQuery({
    queryKey: ["library-catalogs"],
    queryFn: async () => (await listLibraryCatalogs()).data.items,
    enabled: open,
  });
  const icons = {
    builtin: Package,
    local: HardDrive,
    git: FolderGit2,
  };
  function invalidate() {
    void qc.invalidateQueries({
      queryKey: ["library-catalogs"],
    });
    void qc.invalidateQueries({
      queryKey: ["library-apps"],
    });
  }
  const [form, updateForm] = useImmer({
    open: false,
    id: "",
    name: "",
    url: "",
    branch: "",
    public_key: "",
    busy: false,
    errors: {} as Record<string, string>,
    message: "",
  });
  const viewFocus = useViewFocus<HTMLFormElement>(form.open);
  function edit(c?: LibraryCatalog) {
    updateForm((d) => {
      Object.assign(d, {
        open: true,
        id: c?.id ?? "",
        name: c?.name ?? "",
        url: c?.url ?? "",
        branch: c?.branch ?? "",
        public_key: c?.public_key ?? "",
        errors: {},
        message: "",
      });
    });
  }
  async function save() {
    updateForm((d) => {
      d.busy = true;
    });
    updateForm((d) => {
      d.errors = {};
    });
    updateForm((d) => {
      d.message = "";
    });
    const body = {
      name: form.name.trim(),
      url: form.url.trim(),
      branch: form.branch.trim() || undefined,
      public_key: form.public_key.trim(),
    };
    try {
      const { data } = await withSudo(() =>
        form.id
          ? updateLibraryCatalog({
              path: {
                id: form.id,
              },
              body,
            })
          : createLibraryCatalog({
              body,
            }),
      );
      updateForm((d) => {
        d.open = false;
      });
      invalidate();
      notifySuccess(
        t("library.catalogs.saved", {
          name: data.name,
        }),
      );
      if (!form.id) void sync(data);
    } catch (e) {
      const fe = fieldErrors(e);
      updateForm((d) => {
        d.errors = fe.fields;
      });
      updateForm((d) => {
        d.message = fe.message;
      });
    } finally {
      updateForm((d) => {
        d.busy = false;
      });
    }
  }
  const [syncing, setSyncing] = useState("");
  async function sync(c: LibraryCatalog) {
    setSyncing(c.id);
    try {
      const { data } = await syncLibraryCatalog({
        path: {
          id: c.id,
        },
      });
      if (data.error)
        notifyError(
          new Error(
            t("library.catalogs.syncFailed", {
              name: data.name,
              error: data.error,
            }),
          ),
        );
      else notifySuccess(t("library.catalogs.synced", { n: data.apps, name: data.name }));
    } catch (e) {
      notifyError(e);
    } finally {
      setSyncing("");
      invalidate();
    }
  }
  const [removing, updateRemoving] = useImmer({
    open: false,
    busy: false,
    error: "",
    item: null as LibraryCatalog | null,
  });
  async function remove() {
    if (!removing.item) return;
    updateRemoving((d) => {
      d.busy = true;
    });
    updateRemoving((d) => {
      d.error = "";
    });
    try {
      await withSudo(() =>
        deleteLibraryCatalog({
          path: {
            id: removing.item!.id,
          },
        }),
      );
      notifySuccess(
        t("library.catalogs.deleted", {
          name: removing.item!.name,
        }),
      );
      updateRemoving((d) => {
        d.open = false;
      });
      invalidate();
    } catch (e) {
      updateRemoving((d) => {
        d.error = describeError(e);
      });
    } finally {
      updateRemoving((d) => {
        d.busy = false;
      });
    }
  }
  const [prevOpen, setPrevOpen] = useState(open);
  if (open !== prevOpen) {
    setPrevOpen(open);
    if (open)
      updateForm((d) => {
        d.open = false;
      });
  }
  function back() {
    updateForm((d) => {
      d.open = false;
    });
  }
  const ready = !!form.name.trim() && !!form.url.trim() && !!form.public_key.trim();
  return (
    <>
      <Sheet open={open} onOpenChange={onOpenChange}>
        <SheetContent>
          <SheetHeader>
            <SheetTitle>
              {form.open
                ? form.id
                  ? t("library.catalogs.editTitle")
                  : t("library.catalogs.addTitle")
                : t("library.catalogs.title")}
            </SheetTitle>
            <SheetDescription>
              {form.open ? t("library.catalogs.formHint") : t("library.catalogs.hint")}
            </SheetDescription>
          </SheetHeader>
          {form.open ? (
            <SheetBody className="gap-4 p-5">
              <form
                ref={viewFocus}
                id="library-catalog-form"
                className="flex flex-col gap-4"
                onSubmit={(e) => {
                  e.preventDefault();
                  if (ready && !form.busy) void save();
                }}
              >
                <FieldGroup className="gap-4">
                  <Field data-invalid={!!form.errors.name || undefined}>
                    <FieldLabel htmlFor="lcat-name">{t("common.name")}</FieldLabel>
                    <Input
                      id="lcat-name"
                      value={form.name}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.name = e.target.value;
                        })
                      }
                      maxLength={60}
                    />
                    {form.errors.name && <FieldError>{form.errors.name}</FieldError>}
                  </Field>
                  <Field data-invalid={!!form.errors.url || undefined}>
                    <FieldLabel htmlFor="lcat-url">{t("library.catalogs.url")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="lcat-url"
                      value={form.url}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.url = e.target.value;
                        })
                      }
                      placeholder="https://github.com/acme/apps.git"
                    />
                    {form.errors.url && <FieldError>{form.errors.url}</FieldError>}
                  </Field>
                  <Field data-invalid={!!form.errors.branch || undefined}>
                    <FieldLabel htmlFor="lcat-branch">{t("library.catalogs.branch")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="lcat-branch"
                      value={form.branch}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.branch = e.target.value;
                        })
                      }
                      placeholder="main"
                    />
                    {form.errors.branch && <FieldError>{form.errors.branch}</FieldError>}
                  </Field>
                  <Field data-invalid={!!form.errors.public_key || undefined}>
                    <FieldLabel htmlFor="lcat-key">{t("library.catalogs.key")}</FieldLabel>
                    <Textarea
                      id="lcat-key"
                      value={form.public_key}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.public_key = e.target.value;
                        })
                      }
                      placeholder="RWQ…"
                      className="min-h-20 font-mono"
                    />
                    <FieldDescription>{t("library.catalogs.keyHint")}</FieldDescription>
                    {form.errors.public_key && <FieldError>{form.errors.public_key}</FieldError>}
                  </Field>
                </FieldGroup>
                {form.message && <ErrorAlert>{form.message}</ErrorAlert>}
              </form>
            </SheetBody>
          ) : (
            <SheetBody className="gap-3 p-5">
              {list.isError ? (
                <ErrorAlert>{describeError(list.error)}</ErrorAlert>
              ) : list.isPending ? (
                Array.from({ length: 3 }, (_, i) => i + 1).map((i) => (
                  <Skeleton key={i} className="h-20 rounded-lg" />
                ))
              ) : (
                list.data.map((c) => (
                  <Item key={c.id} variant="outline" className="items-start">
                    <ItemMedia variant="icon">
                      <Dynamic is={icons[c.kind]} />
                    </ItemMedia>
                    <ItemContent className="min-w-0">
                      <ItemTitle>
                        {c.name}
                        <Badge variant="secondary">
                          {t("library.catalogs.apps", { count: c.apps })}
                        </Badge>
                      </ItemTitle>
                      {c.kind === "git" ? (
                        <ItemDescription className="truncate font-mono text-xs">
                          {c.url}
                          {c.branch && <>@{c.branch}</>}
                        </ItemDescription>
                      ) : (
                        <ItemDescription className="text-xs">
                          {t(`library.catalogs.kind.${c.kind}`)}
                        </ItemDescription>
                      )}
                      {c.kind === "git" && (
                        <ItemDescription className="text-xs">
                          {c.synced_at
                            ? t("library.catalogs.syncedAt", {
                                when: formatRelative(c.synced_at),
                                commit: (c.commit ?? "").slice(0, 10),
                              })
                            : t("library.catalogs.never")}
                        </ItemDescription>
                      )}
                      {c.error && (
                        <p className="text-destructive-fg font-mono text-xs break-words">
                          {c.error}
                        </p>
                      )}
                    </ItemContent>
                    {c.kind === "git" && (
                      <ItemActions>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          title={t("library.catalogs.sync")}
                          disabled={syncing === c.id}
                          onClick={() => {
                            void sync(c);
                          }}
                        >
                          {syncing === c.id ? <Spinner swap /> : <RefreshCw />}
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          title={t("common.edit")}
                          onClick={() => {
                            edit(c);
                          }}
                        >
                          <Pencil />
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          title={t("common.delete")}
                          onClick={() => {
                            updateRemoving((d) => {
                              Object.assign(d, {
                                open: true,
                                error: "",
                                item: c,
                              });
                            });
                          }}
                        >
                          <Trash2 />
                        </Button>
                      </ItemActions>
                    )}
                  </Item>
                ))
              )}
            </SheetBody>
          )}
          <SheetFooter>
            {form.open ? (
              <>
                <Button type="button" variant="outline" onClick={back}>
                  {t("common.back")}
                </Button>
                <Button type="submit" form="library-catalog-form" disabled={form.busy || !ready}>
                  {form.busy && <Spinner />}
                  {form.id ? t("common.save") : t("library.catalogs.add")}
                </Button>
              </>
            ) : (
              <>
                <Button
                  type="button"
                  variant="outline"
                  onClick={() => {
                    onOpenChange?.(false);
                  }}
                >
                  {t("common.close")}
                </Button>
                <Button
                  type="button"
                  onClick={() => {
                    edit();
                  }}
                >
                  <Plus />
                  {t("library.catalogs.add")}
                </Button>
              </>
            )}
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <ConfirmDialog
        open={removing.open}
        onOpenChange={(v) =>
          updateRemoving((d) => {
            d.open = v;
          })
        }
        title={t("library.catalogs.deleteTitle", {
          name: removing.item?.name ?? "",
        })}
        message={t("library.catalogs.deleteText")}
        action={t("common.delete")}
        busy={removing.busy}
        error={removing.error}
        onConfirm={remove}
      />
    </>
  );
}
