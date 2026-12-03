import { useTranslation } from "react-i18next";
import StatusDot from "@/components/StatusDot";
import { useEffect, useEffectEvent, useImperativeHandle, useState, type Ref } from "react";
import { useEventListener } from "@/lib/hooks";
import { cn } from "@/lib/utils";
import { Dynamic } from "@/lib/dynamic";
import { Download, FileWarning, Lock, X } from "lucide-react";
import { readFile, writeFile, type FileContent } from "@/api/gen";
import { ApiError } from "@/api/http";
import CodeEditor from "@/components/CodeEditor";
import ConfirmDialog from "@/components/ConfirmDialog";
import { baseName, fileIcon, formatSize, languageFor } from "@/components/files/files";
import { Button } from "@/components/ui/button";
import { Spinner } from "@/components/kit/spinner";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

interface FileEditorHandle {
  dirty: boolean;
  close: () => void;
}

type Props = {
  path: string;
  className?: string;
  ref?: Ref<FileEditorHandle>;
  onClose?: () => void;
  onDownload?: (path: string) => void;
  onSaved?: () => void;
};
export default function FileEditor({ path, className, ref, onSaved, onClose, onDownload }: Props) {
  const { t } = useTranslation();
  const [meta, setMeta] = useState<FileContent>();
  const [content, setContent] = useState("");
  const [orig, setOrig] = useState("");
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState("");
  const [saving, setSaving] = useState(false);
  const [conflictOpen, setConflictOpen] = useState(false);
  const [discardOpen, setDiscardOpen] = useState(false);
  const name = baseName(path);
  const lang = languageFor(name);
  const icon = fileIcon({
    name: name,
    type: "file",
  });
  const readonly =
    !meta || meta.truncated || meta.binary || meta.zone === "readonly" || meta.zone === "protected";
  const dirty = !readonly && content !== orig;
  const lines = (() => {
    const s = content;
    return s.endsWith("\r\n") || s.includes("\r\n") ? "CRLF" : "LF";
  })();
  async function load() {
    setLoading(true);
    setError("");
    setMeta(undefined);
    try {
      const { data } = await withSudo(() =>
        readFile({
          query: {
            path: path,
          },
        }),
      );
      setMeta(data);
      setContent(data.content);
      setOrig(data.content);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setLoading(false);
    }
  }
  async function save(force = false) {
    if (!dirty || saving || !meta) return;
    setSaving(true);
    try {
      const { data } = await withSudo(() =>
        writeFile({
          body: {
            path: path,
            content: content,
            base: force ? undefined : meta?.hash,
          },
        }),
      );
      setMeta(data);
      setOrig(data.content);
      setContent(data.content);
      setConflictOpen(false);
      notifySuccess(t("files.editor.saved"));
      onSaved?.();
    } catch (err) {
      if (err instanceof ApiError && err.code === "changed") setConflictOpen(true);
      else notifyError(err);
    } finally {
      setSaving(false);
    }
  }
  function close() {
    if (dirty) setDiscardOpen(true);
    else onClose?.();
  }
  function onKey(e: KeyboardEvent) {
    if ((e.ctrlKey || e.metaKey) && e.key?.toLowerCase() === "s") {
      e.preventDefault();
      void save();
    }
  }
  const hint = (() => {
    const m = meta;
    if (!m) return "";
    if (m.truncated)
      return t("files.editor.tail", {
        size: formatSize(256 * 1024),
      });
    if (m.zone === "readonly" || m.zone === "protected") return t("files.editor.readonly");
    if (/^\.env(\..+)?$/.test(name)) return t("files.editor.envHint");
    return dirty ? t("files.editor.unsaved") : "";
  })();
  const loadOnPath = useEffectEvent(() => void load());
  useEffect(() => {
    loadOnPath();
  }, [path]);
  useEventListener(window, "keydown", onKey);
  useImperativeHandle(ref, () => ({ dirty, close }));
  return (
    <div className={cn("flex min-h-0 min-w-0 flex-col", className)}>
      <div className="flex h-11 shrink-0 items-center gap-2 border-b pr-2 pl-3.5">
        <Dynamic is={icon} className="text-muted-foreground size-3.5 shrink-0" />
        <span title={path} className="min-w-0 flex-1 truncate font-mono text-xs font-medium">
          {name}
        </span>
        {dirty ? (
          <span title={t("files.editor.unsaved")} className="flex">
            <StatusDot tone="warn" />
          </span>
        ) : null}
        {meta && readonly ? <Lock className="text-muted-foreground size-3.5" /> : null}
        <Button
          variant="ghost"
          size="icon-xs"
          aria-label={t("files.actions.download")}
          onClick={() => {
            onDownload?.(path);
          }}
        >
          <Download />
        </Button>
        {!readonly ? (
          <Button
            size="xs"
            disabled={!dirty || saving}
            onClick={() => {
              void save();
            }}
          >
            {saving ? <Spinner /> : null}
            {t("common.save")}
          </Button>
        ) : null}
        <Button variant="ghost" size="icon-xs" aria-label={t("common.close")} onClick={close}>
          <X />
        </Button>
      </div>
      <div className="bg-muted/50 relative min-h-0 flex-1">
        {loading ? (
          <div className="absolute inset-0 flex items-center justify-center">
            <Spinner className="text-muted-foreground" />
          </div>
        ) : error ? (
          <div className="flex h-full flex-col items-center justify-center gap-2 p-6 text-center">
            <FileWarning className="text-muted-foreground size-6" />
            <span className="text-muted-foreground max-w-xs text-xs">{error}</span>
            <Button variant="outline" onClick={() => void load()}>
              {t("files.retry")}
            </Button>
          </div>
        ) : meta?.binary ? (
          <div className="flex h-full flex-col items-center justify-center gap-3 p-6 text-center">
            <FileWarning className="text-muted-foreground size-6" />
            <span className="text-muted-foreground max-w-xs text-xs">
              {t("files.editor.binary")}
            </span>
            <Button
              variant="outline"
              onClick={() => {
                onDownload?.(path);
              }}
            >
              <Download />
              {t("files.actions.download")}
            </Button>
          </div>
        ) : meta ? (
          <CodeEditor
            key={path}
            value={content}
            onValueChange={setContent}
            language={lang.lang}
            readonly={readonly}
            label={name}
          />
        ) : null}
      </div>
      <div className="text-muted-foreground flex h-7.5 shrink-0 items-center gap-3.5 border-t px-3.5 text-xs">
        <span>{lang.label}</span>
        <span>
          {"UTF-8 · "}
          {lines}
        </span>
        {meta ? (
          <span className="truncate">
            {meta.mode}
            {" · "}
            {meta.owner}
            {" · "}
            {formatSize(meta.size)}
          </span>
        ) : null}
        <span className="ml-auto truncate">{hint}</span>
      </div>
      <ConfirmDialog
        open={conflictOpen}
        onOpenChange={setConflictOpen}
        title={t("files.editor.conflictTitle")}
        message={t("files.editor.conflictText")}
        action={t("files.editor.overwrite")}
        busy={saving}
        onConfirm={() => {
          void save(true);
        }}
      />
      <ConfirmDialog
        open={discardOpen}
        onOpenChange={setDiscardOpen}
        title={t("common.unsavedTitle")}
        message={t("common.unsavedText")}
        action={t("common.dontSave")}
        onConfirm={() => {
          onClose?.();
        }}
      />
    </div>
  );
}
