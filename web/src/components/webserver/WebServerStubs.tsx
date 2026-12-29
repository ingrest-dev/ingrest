import { useDebounced } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useState } from "react";
import { produce } from "immer";
import { cn } from "@/lib/utils";
import { Info, Moon, Sun } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  getWebServerTuning,
  listWebServerStubs,
  previewWebServerStub,
  resetWebServerStub,
  updateWebServerStub,
  type EdgeStub,
  type EdgeStubItem,
} from "@/api/gen";
import CodeEditor from "@/components/CodeEditor";
import FormSection from "@/components/FormSection";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { Textarea } from "@/components/ui/textarea";
import { describeError, fieldErrors, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { currentLocale, tx } from "@/i18n";
import { RowButton } from "@/components/kit/row-button";
import { cspNonce } from "@/lib/csp-nonce";

type Code = "503" | "502" | "404" | "421" | "403" | "pow";
type Props = Record<string, never>;
export default function WebServerStubs(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const stubs = useQuery({
    queryKey: ["webserver", "stubs"],
    queryFn: async () => (await listWebServerStubs()).data,
  });
  const tuningQuery = useQuery({
    queryKey: ["webserver", "tuning"],
    queryFn: async () => (await getWebServerTuning()).data,
  });
  const tuning = tuningQuery.data;
  const [selected, setSelected] = useState<Code>("503");
  const [lang, setLang] = useState<string>(currentLocale);
  const [drafts, setDrafts] = useState<Record<string, EdgeStub>>({});
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState("");
  const [theme, setTheme] = useState<"light" | "dark">("light");
  const items = stubs.data?.items ?? [];
  const item = items.find((x) => x.code === selected);
  const languages = stubs.data?.languages ?? [];
  const custom = item?.custom?.[lang];
  const isPow = selected === "pow";
  const canRefresh = selected === "502" || selected === "503";
  function initial(it: EdgeStubItem): EdgeStub {
    const page = it.custom?.[lang] ?? it.builtin[lang] ?? it.builtin.en!;
    return {
      ...page,
      lang: lang,
    };
  }
  function draftKey() {
    return `${selected}/${lang}`;
  }
  if (languages.length && !languages.some((l) => l.code === lang)) setLang(languages[0]!.code);
  function clearErrors() {
    setErrors({});
    setMessage("");
  }
  const [seenItem, setSeenItem] = useState(item);
  const [seenLang, setSeenLang] = useState(lang);
  if (seenItem !== item || seenLang !== lang) {
    setSeenItem(item);
    setSeenLang(lang);
    clearErrors();
  }
  const saved = item ? initial(item) : undefined;
  const draft: EdgeStub = item ? (drafts[draftKey()] ?? saved!) : { mode: "simple" };
  const dirty = !!saved && JSON.stringify(normalize(saved)) !== JSON.stringify(normalize(draft));
  function normalize(s: EdgeStub): EdgeStub {
    if (s.mode === "html")
      return {
        mode: "html",
        lang: s.lang,
        html: s.html ?? "",
      };
    return {
      mode: "simple",
      lang: s.lang,
      title: s.title ?? "",
      text: s.text ?? "",
      link_text: s.link_url ? (s.link_text ?? "") : "",
      link_url: s.link_url ?? "",
      refresh: canRefresh && !!s.refresh,
    };
  }
  function forget(key: string) {
    setDrafts((r) => Object.fromEntries(Object.entries(r).filter(([k]) => k !== key)));
  }
  function edit(fn: (d: EdgeStub) => void) {
    if (!saved) return;
    const next = produce(draft, fn);
    const key = draftKey();
    if (JSON.stringify(normalize(saved)) === JSON.stringify(normalize(next))) forget(key);
    else setDrafts((r) => ({ ...r, [key]: next }));
    return next;
  }
  const body = normalize(draft);
  const debouncedJson = useDebounced(JSON.stringify(body), 300);
  const debounced = JSON.parse(debouncedJson) as EdgeStub;
  const preview = useQuery({
    queryKey: ["webserver", "stub-preview", selected, debounced],
    queryFn: async () =>
      (
        await previewWebServerStub({
          path: {
            code: selected,
          },
          body: debounced,
        })
      ).data.html,
    enabled: debounced.mode === "html" ? !!debounced.html?.trim() : !!debounced.title?.trim(),
    placeholderData: (prev) => prev,
    retry: false,
  });
  const srcdoc = preview.data
    ?.replace(/<meta http-equiv="refresh"[^>]*>/i, "")
    .replace(/<style\b/gi, cspNonce ? `<style nonce="${cspNonce}"` : "<style");
  async function seedHtml(next: EdgeStub) {
    if (next.mode !== "html" || next.html) return;
    const own = saved?.mode === "html" ? saved.html : undefined;
    if (own) {
      edit((d) => {
        d.html = own;
      });
      return;
    }
    const key = draftKey();
    try {
      const res = await previewWebServerStub({
        path: {
          code: selected,
        },
        body: normalize({
          ...next,
          mode: "simple",
        }),
      });
      setDrafts((r) => {
        const cur = r[key];
        if (!cur || cur.mode !== "html" || cur.html) return r;
        return { ...r, [key]: { ...cur, html: res.data.source } };
      });
    } catch (e) {
      fail(e);
    }
  }
  function setMode(mode: EdgeStub["mode"]) {
    if (mode === draft.mode) return;
    const next = edit((d) => {
      d.mode = mode;
    });
    if (next) void seedHtml(next);
  }
  const langOptions = languages.map((l) => ({
    value: l.code,
    label: l.name,
  }));
  const modes = [
    {
      value: "simple" as const,
      label: t("webserver.stubs.simple"),
    },
    {
      value: "html" as const,
      label: t("webserver.stubs.html"),
      disabled: isPow,
    },
  ];
  const themes = [
    {
      value: "light" as const,
      icon: Sun,
    },
    {
      value: "dark" as const,
      icon: Moon,
    },
  ];
  const host = selected === "421" ? "203.0.113.24" : "example.com";
  const unusedDefault = selected === "421" && tuning && tuning.default_server !== "stub";
  function fail(e: unknown) {
    const fe = fieldErrors(e);
    setErrors(fe.fields);
    setMessage(fe.message);
  }
  async function save() {
    setBusy("save");
    setErrors({});
    setMessage("");
    try {
      const key = draftKey();
      await withSudo(() =>
        updateWebServerStub({
          path: {
            code: selected,
          },
          body: body,
        }),
      );
      forget(key);
      notifySuccess(t("webserver.stubs.saved"));
      await qc.invalidateQueries({
        queryKey: ["webserver", "stubs"],
      });
      await qc.invalidateQueries({
        queryKey: ["config-versions"],
      });
    } catch (e) {
      fail(e);
    } finally {
      setBusy("");
    }
  }
  async function reset() {
    forget(draftKey());
    if (!custom) {
      clearErrors();
      return;
    }
    setBusy("reset");
    try {
      await resetWebServerStub({
        path: {
          code: selected,
        },
        query: {
          lang: lang,
        },
      });
      notifySuccess(t("webserver.stubs.resetDone"));
      await qc.invalidateQueries({
        queryKey: ["webserver", "stubs"],
      });
      await qc.invalidateQueries({
        queryKey: ["config-versions"],
      });
    } catch (e) {
      fail(e);
    } finally {
      setBusy("");
    }
  }
  function pick(code: Code) {
    if (code === selected) return;
    setSelected(code);
  }
  return stubs.isPending ? (
    <Skeleton className="h-96" />
  ) : stubs.isError ? (
    <ErrorAlert>{describeError(stubs.error)}</ErrorAlert>
  ) : (
    <div className="grid items-start gap-4 lg:grid-cols-[240px_minmax(0,1fr)]">
      <div className="flex flex-col gap-2">
        {items.map((x) => (
          <RowButton
            key={x.code}
            onClick={() => {
              pick(x.code as Code);
            }}
            className={cn([
              "bg-card flex items-center gap-3 rounded-lg border px-3 py-2.5 text-left transition-colors outline-none focus-visible:ring-2",
              selected === x.code ? "item-on" : "hover:bg-muted/50",
            ])}
          >
            <Badge variant="secondary" className="min-w-9 justify-center font-mono">
              {x.code === "pow" ? "PoW" : x.code}
            </Badge>
            <span className="flex min-w-0 flex-1 flex-col">
              <span className="truncate text-sm font-medium">
                {tx(`webserver.stubs.names.${x.code}`)}
              </span>
              <span className="text-muted-foreground truncate text-xs">
                {tx(`webserver.stubs.uses.${x.code}`)}
              </span>
            </span>
            {Object.keys(x.custom ?? {}).length > 0 && (
              <Badge variant="secondary" className="shrink-0">
                {t("webserver.stubs.custom")}
              </Badge>
            )}
          </RowButton>
        ))}
      </div>
      <div className="flex min-w-0 flex-col gap-6">
        <div className="bg-card overflow-hidden rounded-lg border">
          <div className="bg-muted/50 flex items-center gap-3 border-b px-3 py-2">
            <span aria-hidden="true" className="flex gap-1.5">
              <i className="bg-border size-2.5 rounded-full" />
              <i className="bg-border size-2.5 rounded-full" />
              <i className="bg-border size-2.5 rounded-full" />
            </span>
            <span className="text-muted-foreground flex-1 truncate text-center font-mono text-xs">
              https://
              {host}/
            </span>
            <SegmentedControl
              value={theme}
              onValueChange={setTheme}
              options={themes.map((o) => ({
                value: o.value,
                label: "",
                icon: o.icon,
                title: t(`webserver.stubs.theme.${o.value}`),
              }))}
            />
          </div>
          <div className="relative h-[380px]">
            {srcdoc ? (
              <iframe
                srcDoc={srcdoc}
                sandbox=""
                title={t("webserver.stubs.preview")}
                className="size-full border-0"
                style={{ colorScheme: theme }}
              />
            ) : preview.isError ? (
              <div className="text-muted-foreground flex size-full items-center justify-center p-6 text-center text-sm">
                {t("webserver.stubs.previewFailed")}
              </div>
            ) : (
              <Skeleton className="absolute inset-4" />
            )}
          </div>
        </div>
        <FormSection
          title={tx(`webserver.stubs.names.${selected}`)}
          footer={
            <div className="flex flex-wrap justify-end gap-2 border-t px-4 py-3">
              <Button
                variant={custom ? "outline" : "ghost"}
                disabled={!!busy || (!custom && !dirty)}
                onClick={reset}
              >
                {busy === "reset" && <Spinner />}
                {custom ? t("webserver.stubs.reset") : t("common.discard")}
              </Button>
              <Button disabled={!!busy || !dirty} onClick={save}>
                {busy === "save" && <Spinner />}
                {t("webserver.stubs.save")}
              </Button>
            </div>
          }
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <SegmentedControl value={lang} onValueChange={setLang} options={langOptions} />
            <SegmentedControl value={draft.mode} onValueChange={setMode} options={modes} />
          </div>
          {unusedDefault && (
            <Alert>
              <Info />
              <AlertDescription>{t("webserver.stubs.unusedDefault")}</AlertDescription>
            </Alert>
          )}
          {draft.mode === "simple" ? (
            <>
              <Field data-invalid={!!errors.title || undefined}>
                <FieldLabel htmlFor="stub-title">{t("webserver.stubs.titleLabel")}</FieldLabel>
                <Input
                  id="stub-title"
                  value={draft.title ?? ""}
                  onChange={(e) =>
                    edit((d) => {
                      d.title = e.target.value;
                    })
                  }
                  maxLength={200}
                />
                {errors.title && <FieldError>{errors.title}</FieldError>}
              </Field>
              <Field data-invalid={!!errors.text || undefined}>
                <FieldLabel htmlFor="stub-text">{t("webserver.stubs.textLabel")}</FieldLabel>
                <Textarea
                  id="stub-text"
                  value={draft.text ?? ""}
                  onChange={(e) =>
                    edit((d) => {
                      d.text = e.target.value;
                    })
                  }
                  rows={3}
                  maxLength={2000}
                />
                {errors.text && <FieldError>{errors.text}</FieldError>}
              </Field>
              {!isPow && (
                <div className="grid gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,2fr)]">
                  <Field data-invalid={!!errors.link_text || undefined}>
                    <FieldLabel htmlFor="stub-link-text">
                      {t("webserver.stubs.linkText")}
                    </FieldLabel>
                    <Input
                      id="stub-link-text"
                      value={draft.link_text ?? ""}
                      onChange={(e) =>
                        edit((d) => {
                          d.link_text = e.target.value;
                        })
                      }
                      maxLength={100}
                      placeholder={t("webserver.stubs.linkTextPlaceholder")}
                    />
                    {errors.link_text && <FieldError>{errors.link_text}</FieldError>}
                  </Field>
                  <Field data-invalid={!!errors.link_url || undefined}>
                    <FieldLabel htmlFor="stub-link-url">{t("webserver.stubs.linkUrl")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id="stub-link-url"
                      value={draft.link_url ?? ""}
                      onChange={(e) =>
                        edit((d) => {
                          d.link_url = e.target.value;
                        })
                      }
                      placeholder="https://status.example.com"
                    />
                    {errors.link_url && <FieldError>{errors.link_url}</FieldError>}
                  </Field>
                </div>
              )}
              {canRefresh && (
                <label
                  htmlFor="stub-refresh"
                  className="flex cursor-pointer items-start justify-between gap-4"
                >
                  <span className="flex flex-col gap-0.5">
                    <span className="text-sm font-medium">{t("webserver.stubs.refresh")}</span>
                    <span className="text-muted-foreground text-sm">
                      {t("webserver.stubs.refreshHint")}
                    </span>
                  </span>
                  <Switch
                    id="stub-refresh"
                    checked={!!draft.refresh}
                    onCheckedChange={(v) =>
                      edit((d) => {
                        d.refresh = v;
                      })
                    }
                    className="mt-px"
                  />
                </label>
              )}
            </>
          ) : (
            <Field data-invalid={!!errors.html || undefined}>
              <FieldLabel>HTML</FieldLabel>
              <div className="h-80 overflow-hidden rounded-lg border">
                <CodeEditor
                  value={draft.html ?? ""}
                  language="html"
                  onValueChange={(v: string) => {
                    edit((d) => {
                      d.html = v;
                    });
                  }}
                />
              </div>
              {errors.html && <FieldError>{errors.html}</FieldError>}
            </Field>
          )}
          <FieldDescription className="text-sm">
            {t("webserver.stubs.variables")}{" "}
            {(stubs.data?.variables ?? []).map((v) => (
              <code key={v} className="bg-muted mx-0.5 rounded px-1 py-0.5 font-mono">
                {v}
              </code>
            ))}
            {" · "}
            {t("webserver.stubs.langHint")}
          </FieldDescription>
          {message && <ErrorAlert>{message}</ErrorAlert>}
        </FormSection>
      </div>
    </div>
  );
}
