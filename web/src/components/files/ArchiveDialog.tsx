import { useTranslation } from "react-i18next";
import { useState } from "react";
import FormActions from "@/components/FormActions";
import { archiveFiles, type FileEntry } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { joinPath } from "@/components/files/files";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { describeError } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

type Format = "zip" | "tar.gz" | "tar.zst";
type Props = {
  entries: FileEntry[];
  dir: string;
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onStarted?: (jobId: string) => void;
};
export default function ArchiveDialog({
  entries,
  dir,
  open = false,
  onOpenChange,
  onStarted,
}: Props) {
  const { t } = useTranslation();
  const [format, setFormat] = useState<Format>("tar.gz");
  const [stem, setStem] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const formats = (["zip", "tar.gz", "tar.zst"] as const).map((v) => ({
    value: v,
    label: v,
  }));
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open) {
      setStem(entries.length === 1 ? entries[0]!.name : "archive");
      setError("");
    }
  }
  async function submit() {
    const name = `${stem.trim()}.${format}`;
    if (!stem.trim()) return;
    setBusy(true);
    setError("");
    try {
      const { data } = await withSudo(() =>
        archiveFiles({
          body: {
            paths: entries.map((e) => e.path),
            dest: joinPath(dir, name),
            format: format,
          },
        }),
      );
      onOpenChange?.(false);
      onStarted?.(data.job_id);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[460px]">
        <DialogHeader>
          <DialogTitle>{t("files.archive.title")}</DialogTitle>
          <DialogDescription>
            {t("files.archive.description", { n: entries.length })}
          </DialogDescription>
        </DialogHeader>
        <form
          id="archive-dialog"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <FieldGroup>
            <Field>
              <FieldLabel>{t("files.archive.format")}</FieldLabel>
              <SegmentedControl
                value={format}
                onValueChange={setFormat}
                options={formats}
                className="font-mono"
              />
            </Field>
            <Field>
              <FieldLabel htmlFor="archive-name">{t("files.archive.name")}</FieldLabel>
              <div className="flex items-center gap-1.5">
                <Input
                  className="font-mono"
                  id="archive-name"
                  value={stem}
                  onChange={(e) => setStem(e.target.value)}
                  autoComplete="off"
                  spellCheck="false"
                />
                <span className="text-muted-foreground shrink-0 font-mono text-xs">.{format}</span>
              </div>
            </Field>
          </FieldGroup>
        </form>
        {error ? <ErrorAlert>{error}</ErrorAlert> : null}
        <DialogFooter>
          <FormActions
            form="archive-dialog"
            busy={busy}
            disabled={!stem.trim()}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("files.archive.action")}
          </FormActions>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
