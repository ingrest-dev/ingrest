import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { ExternalLink } from "lucide-react";
import { addPgReplication, type PgInstance, type ReplAdded } from "@/api/gen";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { LinkButton } from "@/components/kit/link-button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Spinner } from "@/components/kit/spinner";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { nodeLabel, useNode } from "@/composables/node";
import { useNodes, useSwitchNode } from "@/composables/nodeSwitch";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";

type Props = {
  instance: PgInstance;
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onAdded?: () => void;
};
export default function PgReplicaAddDialog({
  instance,
  open = false,
  onOpenChange,
  onAdded,
}: Props) {
  const { t } = useTranslation();
  const current = useNode();
  const nodes = useNodes();
  const switchNode = useSwitchNode();
  const others = (nodes.data ?? []).filter((n) => n.id !== current);
  const [form, updateForm] = useImmer({ node: "", name: "", sources: "" });
  const { busy, errors, message, run, clear } = useSubmit({
    known: ["replica_node", "name", "extra_sources"],
  });
  const [added, setAdded] = useState<ReplAdded | null>(null);
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      updateForm({ node: "", name: instance.name, sources: "" });
      clear();
      setAdded(null);
    }
  }
  const node = form.node || (others.find((n) => n.online)?.id ?? "");
  const target = others.find((n) => n.id === (added?.node ?? node));
  function submit() {
    return run(async () => {
      const { data } = await withSudo(() =>
        addPgReplication({
          body: {
            primary_node: current,
            primary_instance: instance.id,
            replica_node: node,
            name: form.name.trim(),
            extra_sources: form.sources.split(/[\s,]+/).filter(Boolean),
          },
        }),
      );
      setAdded(data);
      onAdded?.();
    });
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[560px]">
        <DialogHeader>
          <DialogTitle>
            {added
              ? t("postgres.repl.addedTitle", { node: nodeLabel(target) })
              : t("postgres.repl.addTitle", { name: instance.name })}
          </DialogTitle>
          <DialogDescription>
            {added ? t("postgres.repl.addedHint") : t("postgres.repl.addHint")}
          </DialogDescription>
        </DialogHeader>
        {added ? null : (
          <form
            id="pg-replica"
            onSubmit={(e) => {
              e.preventDefault();
              void submit();
            }}
          >
            <FieldGroup>
              <div className="grid gap-4 sm:grid-cols-2">
                <Field data-invalid={!!errors.replica_node}>
                  <FieldLabel>{t("postgres.repl.node")}</FieldLabel>
                  {others.length ? (
                    <Select
                      value={node}
                      onValueChange={(v) =>
                        updateForm((d) => {
                          d.node = String(v);
                        })
                      }
                    >
                      <SelectTrigger className="w-full">
                        <SelectValue placeholder={t("postgres.repl.pickNode")} />
                      </SelectTrigger>
                      <SelectContent>
                        {others.map((n) => (
                          <SelectItem
                            key={n.id}
                            value={n.id}
                            disabled={!n.online}
                            hint={n.online ? undefined : t("postgres.repl.offline")}
                          >
                            {nodeLabel(n)}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  ) : (
                    <FieldDescription>
                      {nodes.isPending ? "…" : t("postgres.repl.noNodes")}
                    </FieldDescription>
                  )}
                  {errors.replica_node ? (
                    <FieldError>{errors.replica_node}</FieldError>
                  ) : others.length && !others.some((n) => n.online) ? (
                    <FieldDescription>{t("postgres.repl.noneOnline")}</FieldDescription>
                  ) : null}
                </Field>
                <Field data-invalid={!!errors.name}>
                  <FieldLabel htmlFor="pg-replica-name">{t("postgres.repl.name")}</FieldLabel>
                  <Input
                    id="pg-replica-name"
                    className="font-mono"
                    value={form.name}
                    onChange={(e) =>
                      updateForm((d) => {
                        d.name = e.target.value;
                      })
                    }
                    autoComplete="off"
                  />
                  {errors.name ? (
                    <FieldError>{errors.name}</FieldError>
                  ) : (
                    <FieldDescription>{t("postgres.repl.nameHint")}</FieldDescription>
                  )}
                </Field>
              </div>
              <Field data-invalid={!!errors.extra_sources}>
                <FieldLabel htmlFor="pg-replica-sources">{t("postgres.repl.sources")}</FieldLabel>
                <Input
                  id="pg-replica-sources"
                  className="font-mono"
                  value={form.sources}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.sources = e.target.value;
                    })
                  }
                  placeholder="203.0.113.7"
                  autoComplete="off"
                />
                {errors.extra_sources ? (
                  <FieldError>{errors.extra_sources}</FieldError>
                ) : (
                  <FieldDescription>{t("postgres.repl.sourcesHint")}</FieldDescription>
                )}
              </Field>
            </FieldGroup>
            {message ? <ErrorAlert className="mt-4">{message}</ErrorAlert> : null}
          </form>
        )}
        <DialogFooter>
          {added ? (
            <>
              <Button
                variant="outline"
                onClick={() => {
                  onOpenChange?.(false);
                  void switchNode(added.node, `/jobs/${added.job_id}`);
                }}
              >
                <ExternalLink />
                {t("postgres.repl.openJob", { node: nodeLabel(target) })}
              </Button>
              <Button onClick={() => onOpenChange?.(false)}>{t("common.close")}</Button>
            </>
          ) : (
            <>
              {others.length ? null : (
                <LinkButton variant="outline" to="/nodes">
                  {t("postgres.repl.addNode")}
                </LinkButton>
              )}
              <Button variant="outline" disabled={busy} onClick={() => onOpenChange?.(false)}>
                {t("common.cancel")}
              </Button>
              <Button type="submit" form="pg-replica" disabled={busy || !node || !form.name.trim()}>
                {busy ? <Spinner /> : null}
                {t("postgres.repl.add")}
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
