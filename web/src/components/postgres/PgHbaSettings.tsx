import { useTranslation } from "react-i18next";
import { useEffect, useState, type ReactNode } from "react";
import { cn } from "@/lib/utils";
import { TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { getPgHba, updatePgHba, type PgHba, type PgHbaInput } from "@/api/gen";
import CodeView from "@/components/CodeView";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { SheetFooter } from "@/components/kit/sheet";
import { SheetBody } from "@/components/kit/sheet-layout";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Textarea } from "@/components/ui/textarea";
import { describeError, notifySuccess } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

type Form = { preset: PgHbaInput["preset"]; extra: string };

function fromHba(h?: PgHba): Form {
  return {
    preset: !h || h.preset === "unknown" ? "open" : h.preset,
    extra: h?.extra.join("\n") ?? "",
  };
}

type Props = {
  instanceId: string;
  children?: ReactNode;
  onDirtyChange?: (value: boolean) => void;
};
export default function PgHbaSettings({ instanceId, children, onDirtyChange }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const hba = useQuery({
    queryKey: ["pg-hba", instanceId],
    queryFn: async () =>
      (
        await getPgHba({
          path: {
            id: instanceId,
          },
        })
      ).data,
  });
  const base = fromHba(hba.data);
  const [draft, setDraft] = useState<Form | null>(null);
  const form = draft ?? base;
  const dirty = !!draft && (draft.preset !== base.preset || draft.extra !== base.extra);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const presets: PgHbaInput["preset"][] = ["open", "private", "own"];
  useEffect(() => {
    onDirtyChange?.(dirty);
    return () => onDirtyChange?.(false);
  }, [dirty, onDirtyChange]);
  function reset() {
    setDraft(null);
    setError("");
  }
  async function save() {
    setBusy(true);
    setError("");
    try {
      const { data } = await withSudo(() =>
        updatePgHba({
          path: {
            id: instanceId,
          },
          body: {
            preset: form.preset,
            extra: form.extra.split("\n").filter((l) => l.trim()),
          },
        }),
      );
      qc.setQueryData(["pg-hba", instanceId], data);
      setDraft(null);
      notifySuccess(t("postgres.hba.saved"));
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <SheetBody className="gap-4 p-5">
        {children}
        <p className="text-muted-foreground text-sm">{t("postgres.hba.hint")}</p>
        {hba.isPending ? (
          <Skeleton className="h-40" />
        ) : hba.isError ? (
          <ErrorAlert>{describeError(hba.error)}</ErrorAlert>
        ) : (
          <form
            id="pg-hba"
            className="flex flex-col gap-4"
            onSubmit={(e) => {
              e.preventDefault();
              void save();
            }}
          >
            {hba.data?.preset === "unknown" ? (
              <Alert variant="warning">
                <TriangleAlert />
                <AlertDescription>{t("postgres.hba.unknown")}</AlertDescription>
              </Alert>
            ) : null}
            <RadioGroup
              value={form.preset}
              onValueChange={(v) => setDraft({ ...form, preset: v as PgHbaInput["preset"] })}
              className="gap-2"
            >
              {presets.map((p) => (
                <Label
                  key={p}
                  className={cn([
                    "choice flex cursor-pointer items-start gap-3 rounded-lg border p-3 font-normal",
                    form.preset === p && "choice-on",
                  ])}
                >
                  <RadioGroupItem value={p} className="mt-0.5" />
                  <span className="flex flex-col gap-0.5">
                    <span className="text-sm font-medium">{t(`postgres.hba.presets.${p}`)}</span>
                    <span className="text-muted-foreground text-sm">
                      {t(`postgres.hba.presets.${p}Hint`)}
                    </span>
                  </span>
                </Label>
              ))}
            </RadioGroup>
            <div className="flex flex-col gap-1.5">
              <Label htmlFor="hba-extra">{t("postgres.hba.extra")}</Label>
              <Textarea
                className="font-mono"
                id="hba-extra"
                value={form.extra}
                onChange={(e) => setDraft({ ...form, extra: e.target.value })}
                rows={3}
                placeholder="host shop shop 10.0.0.0/8 scram-sha-256"
              />
              <span className="text-muted-foreground text-sm">{t("postgres.hba.extraHint")}</span>
            </div>
            {hba.data ? (
              <CodeView text={hba.data.content} title="pg_hba.conf" maxHeight="200px" />
            ) : null}
            {error ? <ErrorAlert>{error}</ErrorAlert> : null}
          </form>
        )}
      </SheetBody>
      <SheetFooter>
        {dirty ? (
          <Button type="button" variant="outline" disabled={busy} onClick={reset}>
            {t("common.cancel")}
          </Button>
        ) : null}
        <Button type="submit" form="pg-hba" disabled={busy || !hba.data}>
          {busy ? <Spinner /> : null}
          {t("postgres.hba.apply")}
        </Button>
      </SheetFooter>
    </>
  );
}
