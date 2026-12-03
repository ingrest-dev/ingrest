import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useImmer } from "use-immer";
import { Dynamic } from "@/lib/dynamic";
import {
  FileText,
  GitPullRequest,
  Hammer,
  Lock,
  Pencil,
  Play,
  Plus,
  RotateCw,
  Trash2,
} from "lucide-react";
import type { App } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { guessEnv, mergeRows, parseEnv, type EnvRow, type EnvScope } from "@/components/deploy/app";
import { Button } from "@/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import EmptyRow from "@/components/EmptyRow";
import ListCard from "@/components/ListCard";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";

type Props = {
  app: App;
  rows: EnvRow[];
  previews: boolean;
  onChange: (rows: EnvRow[]) => void;
  restartable?: boolean;
  restarting?: boolean;
  onRestart?: () => void;
};
export default function AppEnv({
  app,
  rows,
  previews,
  onChange,
  restartable,
  restarting,
  onRestart,
}: Props) {
  const { t } = useTranslation();
  const scopeOptions = [
    {
      value: "runtime" as EnvScope,
      label: t("deploy.env.runtime"),
    },
    {
      value: "build" as EnvScope,
      label: t("deploy.env.build"),
    },
    {
      value: "both" as EnvScope,
      label: t("deploy.env.both"),
    },
  ];
  const scopeIcon = {
    runtime: Play,
    build: Hammer,
    both: Hammer,
  };
  function scopeLabel(r: EnvRow) {
    if (r.secret)
      return r.scope === "runtime"
        ? t("deploy.env.secret")
        : `${t("deploy.env.secret")} · ${r.scope === "build" ? "build" : "build + runtime"}`;
    return r.scope === "both" ? "build + runtime" : r.scope;
  }
  function save(next: EnvRow[]) {
    onChange(next);
    return true;
  }
  const [varOpen, setVarOpen] = useState(false);
  const [editKey, setEditKey] = useState("");
  const [form, updateForm] = useImmer<EnvRow>({
    key: "",
    value: "",
    scope: "runtime",
    secret: false,
  });
  const [formError, setFormError] = useState("");
  function openVar(r?: EnvRow) {
    setEditKey(r?.key ?? "");
    updateForm(
      r
        ? {
            ...r,
            value: r.secret ? "" : r.value,
          }
        : {
            key: "",
            value: "",
            scope: "runtime",
            secret: false,
            preview: true,
          },
    );
    setFormError("");
    setVarOpen(true);
  }
  function onKey(key: string) {
    updateForm((d) => {
      d.key = key;
      if (!editKey) {
        const g = guessEnv(key);
        d.secret = g.secret;
        d.scope = g.scope;
        d.preview = !g.secret;
      }
    });
  }
  function saveVar() {
    const key = form.key.trim();
    if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(key)) {
      setFormError(t("deploy.env.badKey"));
      return;
    }
    if (key !== editKey && rows.some((r) => r.key === key)) {
      setFormError(t("deploy.env.exists"));
      return;
    }
    const row: EnvRow = {
      ...form,
      key,
      stored: editKey === key && form.stored && !form.value,
    };
    const next = editKey ? rows.map((r) => (r.key === editKey ? row : r)) : [...rows, row];
    save(next);
    setVarOpen(false);
  }
  function remove(r: EnvRow) {
    save(rows.filter((x) => x.key !== r.key));
  }
  const [pasteOpen, setPasteOpen] = useState(false);
  const [pasteText, setPasteText] = useState("");
  const parsed = parseEnv(pasteText);
  function openPaste() {
    setPasteText("");
    setPasteOpen(true);
  }
  function savePaste() {
    save(mergeRows(rows, parsed));
    setPasteOpen(false);
  }
  return (
    <>
      <div className="flex flex-col gap-2">
        <ListCard
          title={t("deploy.sections.variables")}
          action={
            <div className="flex gap-2">
              <Button
                variant="outline"
                onClick={() => {
                  openVar();
                }}
              >
                <Plus />
                {t("deploy.env.add")}
              </Button>
              <Button variant="outline" onClick={openPaste}>
                <FileText />
                {t("deploy.env.paste")}
              </Button>
            </div>
          }
        >
          {!rows.length ? (
            <EmptyRow>
              {t("deploy.env.empty")}
              {". "}
              {t("deploy.env.hint")}
            </EmptyRow>
          ) : (
            <div>
              {rows.map((r) => (
                <div
                  key={r.key}
                  className="group border-accent grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-0.5 border-b px-3 py-2 last:border-b-0 sm:grid-cols-[minmax(0,220px)_minmax(0,1fr)_auto_auto]"
                >
                  <code title={r.key} className="truncate font-mono text-xs font-medium">
                    {r.key}
                  </code>
                  <span
                    title={r.secret ? "" : r.value}
                    className="text-muted-foreground col-span-2 row-start-2 truncate font-mono text-xs sm:col-span-1 sm:row-start-auto"
                  >
                    {r.secret ? "••••••••••••" : r.value || '""'}
                  </span>
                  <span className="text-muted-foreground flex items-center gap-1 text-xs whitespace-nowrap">
                    {r.secret ? (
                      <Lock className="size-3" />
                    ) : (
                      <Dynamic is={scopeIcon[r.scope]} className="size-3" />
                    )}
                    {scopeLabel(r)}
                    {previews && r.preview && (
                      <>
                        {" · "}
                        <GitPullRequest className="size-3" />
                        {t("deploy.env.inPreviews")}
                      </>
                    )}
                  </span>
                  <span className="hidden gap-0.5 group-focus-within:flex group-hover:flex sm:flex sm:opacity-0 sm:group-focus-within:opacity-100 sm:group-hover:opacity-100">
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("common.edit")}
                      onClick={() => {
                        openVar(r);
                      }}
                    >
                      <Pencil />
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={t("common.delete")}
                      onClick={() => {
                        remove(r);
                      }}
                    >
                      <Trash2 />
                    </Button>
                  </span>
                </div>
              ))}
            </div>
          )}
        </ListCard>
        <div className="flex flex-wrap items-center justify-between gap-2 px-1">
          <span className="text-muted-foreground text-sm">
            {app.current ? t("deploy.env.restartHint") : t("deploy.env.applyHint")}
          </span>
          {app.current && (
            <Button
              variant="outline"
              disabled={!restartable || restarting}
              onClick={() => {
                onRestart?.();
              }}
            >
              {restarting ? <Spinner swap /> : <RotateCw />}
              {t("deploy.restart")}
            </Button>
          )}
        </div>
      </div>
      <Sheet open={varOpen} onOpenChange={setVarOpen}>
        <SheetContent>
          <SheetHeader>
            <SheetTitle>
              {editKey ? t("deploy.env.editTitle") : t("deploy.env.addTitle")}
            </SheetTitle>
            <SheetDescription>{t("deploy.env.secretHint")}</SheetDescription>
          </SheetHeader>
          <SheetBody className="p-5">
            <form
              id="env-var"
              onSubmit={(e) => {
                e.preventDefault();
                saveVar();
              }}
            >
              <FieldGroup className="gap-4">
                <Field data-invalid={!!formError || undefined}>
                  <FieldLabel htmlFor="env-key">{t("deploy.env.key")}</FieldLabel>
                  <Input
                    className="font-mono"
                    id="env-key"
                    value={form.key}
                    onChange={(e) => onKey(e.target.value)}
                    autoComplete="off"
                    spellCheck="false"
                    placeholder="DATABASE_URL"
                    required
                  />
                  {formError && <FieldError>{formError}</FieldError>}
                </Field>
                <Field>
                  <FieldLabel htmlFor="env-value">{t("deploy.env.value")}</FieldLabel>
                  {form.secret ? (
                    <Input
                      className="font-mono"
                      id="env-value"
                      value={form.value}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.value = e.target.value;
                        })
                      }
                      autoComplete="off"
                      spellCheck="false"
                      type="password"
                      placeholder={form.stored ? t("deploy.env.keepStored") : ""}
                    />
                  ) : (
                    <Textarea
                      className="font-mono"
                      id="env-value"
                      value={form.value}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.value = e.target.value;
                        })
                      }
                      rows={3}
                      autoComplete="off"
                      spellCheck="false"
                    />
                  )}
                </Field>
                <Field>
                  <FieldLabel>{t("deploy.env.scope")}</FieldLabel>
                  <SegmentedControl
                    value={form.scope}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.scope = v;
                      })
                    }
                    options={scopeOptions}
                  />
                </Field>
                <Label className="flex items-center gap-2 text-sm font-normal">
                  <Switch
                    checked={form.secret}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.secret = v;
                        d.preview = !v;
                      })
                    }
                  />
                  {t("deploy.env.secretToggle")}
                </Label>
                {previews && (
                  <Field>
                    <Label className="flex items-center gap-2 text-sm font-normal">
                      <Switch
                        checked={!!form.preview}
                        onCheckedChange={(v) =>
                          updateForm((d) => {
                            d.preview = v;
                          })
                        }
                      />
                      {t("deploy.env.previewToggle")}
                    </Label>
                    <FieldDescription>{t("deploy.env.previewHint")}</FieldDescription>
                  </Field>
                )}
              </FieldGroup>
            </form>
          </SheetBody>
          <SheetFooter>
            <Button
              type="button"
              variant="outline"
              onClick={() => {
                setVarOpen(false);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button type="submit" form="env-var" disabled={!form.key.trim()}>
              {t("common.apply")}
            </Button>
          </SheetFooter>
        </SheetContent>
      </Sheet>
      <Dialog open={pasteOpen} onOpenChange={setPasteOpen}>
        <DialogContent className="sm:max-w-[560px]">
          <DialogHeader>
            <DialogTitle>{t("deploy.env.pasteTitle")}</DialogTitle>
            <DialogDescription>{t("deploy.env.pasteHint")}</DialogDescription>
          </DialogHeader>
          <Textarea
            value={pasteText}
            onChange={(e) => setPasteText(e.target.value)}
            rows={9}
            spellCheck="false"
            placeholder={"NODE_ENV=production\nDATABASE_URL=postgres://…"}
            className="min-h-[200px] font-mono"
          />
          <p className="text-muted-foreground text-sm">
            {parsed.length
              ? t("deploy.env.parsed", { count: parsed.length })
              : t("deploy.env.nothing")}
          </p>
          <DialogFooter>
            <Button
              variant="outline"
              onClick={() => {
                setPasteOpen(false);
              }}
            >
              {t("common.cancel")}
            </Button>
            <Button disabled={!parsed.length} onClick={savePaste}>
              {t("deploy.env.import")}
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  );
}
