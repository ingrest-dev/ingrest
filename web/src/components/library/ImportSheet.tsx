import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useEffect, useRef, useState } from "react";
import { tx } from "@/i18n";
import { ArrowLeft, CircleAlert, TriangleAlert } from "lucide-react";
import { useQueryClient } from "@tanstack/react-query";
import { getLibraryLocalApp, importLibraryApp, saveLibraryLocalApp } from "@/api/gen";
import CodeEditor from "@/components/CodeEditor";
import SegmentedControl from "@/components/SegmentedControl";
import { slugify } from "@/components/library/library";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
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
import { describeError, fieldErrors, notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type Props = {
  slug: string | null;
  categories: string[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onSaved?: (slug: string) => void };
export default function ImportSheet({
  slug,
  categories,
  open = false,
  onOpenChange,
  onSaved,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const editing = !!slug;
  const [src, updateSrc] = useImmer({
    kind: "compose" as "compose" | "dokploy",
    name: "",
    slug: "",
    category: "other",
    compose: "",
    template: "",
    service: "",
    port: "",
  });
  const [manifest, setManifest] = useState("");
  const [baseline, setBaseline] = useState("");
  const [warnings, setWarnings] = useState<string[]>([]);
  const [invalid, setInvalid] = useState("");
  const [step, setStep] = useState<"source" | "manifest">("source");
  const [loading, setLoading] = useState(false);
  const { busy, errors, message, run, clear, setMessage } = useSubmit({
    known: ["name", "slug", "service", "port", "compose", "template"],
  });
  const slugTouched = useRef(false);
  const [seen, setSeen] = useState<{ open: boolean; slug: string | null } | null>(null);
  if (!seen || seen.open !== open || seen.slug !== slug) {
    setSeen({ open, slug });
    if (open) {
      updateSrc((d) => {
        Object.assign(d, {
          kind: "compose",
          name: "",
          slug: "",
          category: "other",
          compose: "",
          template: "",
          service: "",
          port: "",
        });
      });
      clear();
      setWarnings([]);
      setInvalid("");
      setManifest("");
      setBaseline("");
      setStep(slug ? "manifest" : "source");
      setLoading(!!slug);
    }
  }
  useEffect(() => {
    if (!open) return;
    slugTouched.current = false;
    if (!slug) return;
    void (async () => {
      try {
        const m = (await getLibraryLocalApp({ path: { slug } })).data.manifest;
        setManifest(m);
        setBaseline(m);
      } catch (e) {
        setMessage(describeError(e));
      } finally {
        setLoading(false);
      }
    })();
  }, [open, slug, setMessage]);
  function setName(n: string) {
    updateSrc((d) => {
      d.name = n;
      if (!slugTouched.current) d.slug = slugify(n);
    });
  }
  const kinds = [
    {
      value: "compose" as const,
      label: "compose.yml",
    },
    {
      value: "dokploy" as const,
      label: "Dokploy",
    },
  ];
  function convert() {
    return run(async () => {
      const { data } = await importLibraryApp({
        body: {
          kind: src.kind,
          name: src.name.trim(),
          slug: src.slug.trim(),
          category: src.category,
          compose: src.compose,
          template: src.kind === "dokploy" ? src.template : undefined,
          service: src.service.trim() || undefined,
          port: src.port ? Number(src.port) : undefined,
        },
      });
      setManifest(data.manifest);
      setWarnings(data.warnings);
      setInvalid(data.error ?? "");
      setStep("manifest");
    });
  }
  function save() {
    return run(
      async () => {
        const { data } = await withSudo(() =>
          saveLibraryLocalApp({
            body: {
              manifest: manifest,
              replace: editing,
            },
          }),
        );
        void qc.invalidateQueries({
          queryKey: ["library-apps"],
        });
        void qc.invalidateQueries({
          queryKey: ["library-catalogs"],
        });
        notifySuccess(
          t("library.import.saved", {
            name: data.manifest.name,
          }),
        );
        setBaseline(manifest);
        onOpenChange?.(false);
        onSaved?.(data.manifest.slug);
      },
      (e) => {
        const fe = fieldErrors(e);
        setMessage(
          Object.entries(fe.fields)
            .map(([k, v]) => `${k}: ${v}`)
            .join("\n") || fe.message,
        );
        return true;
      },
    );
  }
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="lg">
        <SheetHeader>
          <SheetTitle>
            {editing
              ? t("library.import.editTitle", {
                  slug,
                })
              : t("library.import.title")}
          </SheetTitle>
          <SheetDescription>
            {editing ? t("library.import.editHint") : t("library.import.hint")}
          </SheetDescription>
        </SheetHeader>
        <SheetBody className="gap-4 p-5">
          {step === "source" ? (
            <>
              <SegmentedControl
                value={src.kind}
                onValueChange={(v) =>
                  updateSrc((d) => {
                    d.kind = v;
                  })
                }
                options={kinds}
              />
              <div className="grid gap-4 sm:grid-cols-2">
                <Field data-invalid={!!errors.name || undefined}>
                  <FieldLabel htmlFor="lim-name">{t("common.name")}</FieldLabel>
                  <Input
                    id="lim-name"
                    value={src.name}
                    onChange={(e) => setName(e.target.value)}
                    maxLength={60}
                    placeholder="My app"
                  />
                  {errors.name && <FieldError>{errors.name}</FieldError>}
                </Field>
                <Field data-invalid={!!errors.slug || undefined}>
                  <FieldLabel htmlFor="lim-slug">Slug</FieldLabel>
                  <Input
                    className="font-mono"
                    id="lim-slug"
                    value={src.slug}
                    onChange={(e) =>
                      updateSrc((d) => {
                        d.slug = e.target.value;
                      })
                    }
                    maxLength={40}
                    onInput={() => {
                      slugTouched.current = true;
                    }}
                  />
                  {errors.slug && <FieldError>{errors.slug}</FieldError>}
                </Field>
                <Field>
                  <FieldLabel>{t("library.import.category")}</FieldLabel>
                  <Select
                    value={src.category}
                    onValueChange={(v) =>
                      updateSrc((d) => {
                        d.category = v;
                      })
                    }
                  >
                    <SelectTrigger className="w-full">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {categories.map((c) => (
                        <SelectItem key={c} value={c}>
                          {tx(`library.categories.${c}`, { defaultValue: c })}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </Field>
                <div className="grid grid-cols-[1fr_96px] gap-2">
                  <Field data-invalid={!!errors.service || undefined}>
                    <FieldLabel htmlFor="lim-svc">{t("library.import.service")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="lim-svc"
                      value={src.service}
                      onChange={(e) =>
                        updateSrc((d) => {
                          d.service = e.target.value;
                        })
                      }
                      placeholder={t("library.import.auto")}
                    />
                  </Field>
                  <Field data-invalid={!!errors.port || undefined}>
                    <FieldLabel htmlFor="lim-port">{t("library.import.port")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="lim-port"
                      value={src.port}
                      onChange={(e) =>
                        updateSrc((d) => {
                          d.port = e.target.value;
                        })
                      }
                      type="number"
                      placeholder="80"
                    />
                  </Field>
                </div>
              </div>
              <Field data-invalid={!!errors.compose || undefined}>
                <CodeEditor
                  value={src.compose}
                  onValueChange={(v) =>
                    updateSrc((d) => {
                      d.compose = v;
                    })
                  }
                  language="yaml"
                  label="compose.yml"
                  className="min-h-[260px]"
                />
                {errors.compose && (
                  <FieldError className="font-mono text-xs whitespace-pre-wrap">
                    {errors.compose}
                  </FieldError>
                )}
              </Field>
              {src.kind === "dokploy" && (
                <Field data-invalid={!!errors.template || undefined}>
                  <CodeEditor
                    value={src.template}
                    onValueChange={(v) =>
                      updateSrc((d) => {
                        d.template = v;
                      })
                    }
                    language="toml"
                    label="template.toml"
                    className="min-h-[200px]"
                  />
                  <FieldDescription>
                    {t("library.import.dokployHint", {
                      domain: "${domain}",
                    })}
                  </FieldDescription>
                  {errors.template && (
                    <FieldError className="font-mono text-xs whitespace-pre-wrap">
                      {errors.template}
                    </FieldError>
                  )}
                </Field>
              )}
            </>
          ) : loading ? (
            <Skeleton className="h-[420px]" />
          ) : (
            <>
              {warnings.length > 0 && (
                <Alert variant="warning">
                  <TriangleAlert />
                  <AlertTitle>{t("library.import.warnings")}</AlertTitle>
                  <AlertDescription>
                    <ul className="list-disc pl-4">
                      {warnings.map((w) => (
                        <li key={w}>{w}</li>
                      ))}
                    </ul>
                  </AlertDescription>
                </Alert>
              )}
              {invalid && (
                <Alert variant="destructive">
                  <CircleAlert />
                  <AlertTitle>{t("library.import.invalid")}</AlertTitle>
                  <AlertDescription className="font-mono text-xs whitespace-pre-wrap">
                    {invalid}
                  </AlertDescription>
                </Alert>
              )}
              <CodeEditor
                value={manifest}
                onValueChange={setManifest}
                baseline={editing ? baseline : undefined}
                language="yaml"
                label="app.yaml"
                className="min-h-[480px]"
              />
              <p className="text-muted-foreground text-sm">
                {t("library.import.manifestHint", {
                  port: "127.0.0.1:${INGREST_PORT}",
                })}
              </p>
            </>
          )}
          {message && <ErrorAlert>{message}</ErrorAlert>}
        </SheetBody>
        <SheetFooter>
          {step === "manifest" && !editing && (
            <Button
              variant="outline"
              onClick={() => {
                setStep("source");
              }}
              className="mr-auto"
            >
              <ArrowLeft />
              {t("library.import.back")}
            </Button>
          )}
          {step === "source" ? (
            <Button
              disabled={busy || !src.name.trim() || !src.slug.trim() || !src.compose.trim()}
              onClick={convert}
            >
              {busy && <Spinner />}
              {t("library.import.convert")}
            </Button>
          ) : (
            <Button
              disabled={busy || !manifest.trim() || (editing && manifest === baseline)}
              onClick={save}
            >
              {busy && <Spinner />}
              {t("library.import.save")}
            </Button>
          )}
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
