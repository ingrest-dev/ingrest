import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import SearchSelect from "@/components/SearchSelect";
import { Check } from "lucide-react";
import { createPgDatabase, type PgCredentials, type PgRole } from "@/api/gen";
import SegmentedControl from "@/components/SegmentedControl";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldDescription, FieldError, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { Chip } from "@/components/kit/chip";

type Props = {
  instanceId: string;
  extensions: string[];
  roles: PgRole[];
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onCreated?: (creds: PgCredentials) => void;
};
export default function PgDatabaseDialog({
  instanceId,
  extensions,
  roles,
  open = false,
  onOpenChange,
  onCreated,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    name: "",
    ownerMode: "new" as "new" | "existing",
    owner: "",
    extensions: [] as string[],
    limit: "",
  });
  const { busy, errors, message, run, clear } = useSubmit({
    known: ["name", "owner", "extensions", "connection_limit"],
  });
  const owners = roles.filter((r) => r.login);
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      updateForm({
        name: "",
        ownerMode: "new",
        owner: "",
        extensions: [],
        limit: "",
      });
      clear();
    }
  }
  const ownerOptions = [
    {
      value: "new" as const,
      label: t("postgres.db.ownerNew"),
    },
    {
      value: "existing" as const,
      label: t("postgres.db.ownerExisting"),
    },
  ];
  function toggleExt(e: string) {
    const i = form.extensions.indexOf(e);
    if (i >= 0)
      updateForm((d) => {
        d.extensions.splice(i, 1);
      });
    else
      updateForm((d) => {
        d.extensions.push(e);
      });
  }
  function submit() {
    return run(async () => {
      const { data } = await withSudo(() =>
        createPgDatabase({
          path: {
            id: instanceId,
          },
          body: {
            name: form.name.trim(),
            owner: form.ownerMode === "existing" ? form.owner : "",
            extensions: form.extensions,
            connection_limit: form.limit.trim() === "" ? undefined : Number(form.limit),
          },
        }),
      );
      onOpenChange?.(false);
      onCreated?.(data);
    });
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[560px]">
        <DialogHeader>
          <DialogTitle>{t("postgres.db.createTitle")}</DialogTitle>
          <DialogDescription>{t("postgres.db.createHint")}</DialogDescription>
        </DialogHeader>
        <form
          id="pg-db"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <FieldGroup>
            <div className="grid gap-4 sm:grid-cols-2">
              <Field data-invalid={!!errors.name}>
                <FieldLabel htmlFor="pg-db-name">{t("postgres.db.name")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="pg-db-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                    })
                  }
                  placeholder="myapp"
                  autoComplete="off"
                />
                <FieldDescription>{t("postgres.db.nameHint")}</FieldDescription>
                {errors.name ? <FieldError>{errors.name}</FieldError> : null}
              </Field>
              <Field data-invalid={!!errors.owner}>
                <FieldLabel>{t("postgres.db.owner")}</FieldLabel>
                <SegmentedControl
                  value={form.ownerMode}
                  onValueChange={(v) =>
                    updateForm((d) => {
                      d.ownerMode = v;
                    })
                  }
                  options={ownerOptions}
                />
                {form.ownerMode === "existing" && owners.length ? (
                  <SearchSelect
                    value={form.owner}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.owner = v;
                      })
                    }
                    mono
                    options={owners.map((r) => ({
                      value: r.name,
                      label: r.name,
                    }))}
                    placeholder={t("postgres.db.pickOwner")}
                  />
                ) : form.ownerMode === "existing" ? (
                  <FieldDescription>{t("postgres.db.noOwners")}</FieldDescription>
                ) : (
                  <FieldDescription>
                    {t("postgres.db.ownerNewHint", {
                      name: form.name.trim() || "myapp",
                    })}
                  </FieldDescription>
                )}
                {errors.owner ? <FieldError>{errors.owner}</FieldError> : null}
              </Field>
            </div>
            <Field data-invalid={!!errors.extensions}>
              <FieldLabel>{t("postgres.db.extensions")}</FieldLabel>
              <div className="flex flex-wrap gap-1.5">
                {extensions.map((e) => (
                  <Chip
                    selected={form.extensions.includes(e)}
                    key={e}
                    onClick={() => {
                      toggleExt(e);
                    }}
                    className="font-mono"
                  >
                    {form.extensions.includes(e) ? <Check /> : null}
                    {e}
                  </Chip>
                ))}
              </div>
              {errors.extensions ? <FieldError>{errors.extensions}</FieldError> : null}
            </Field>
            <div className="grid gap-4 sm:grid-cols-2">
              <Field data-invalid={!!errors.connection_limit}>
                <FieldLabel htmlFor="pg-db-limit">{t("postgres.db.connLimit")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="pg-db-limit"
                  value={form.limit}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.limit = e.target.value;
                    })
                  }
                  inputMode="numeric"
                  placeholder={t("postgres.db.noLimit")}
                />
                {errors.connection_limit ? (
                  <FieldError>{errors.connection_limit}</FieldError>
                ) : null}
              </Field>
            </div>
          </FieldGroup>
          {message ? <ErrorAlert className="mt-4">{message}</ErrorAlert> : null}
        </form>
        <DialogFooter>
          <FormActions
            form="pg-db"
            busy={busy}
            disabled={!form.name.trim() || (form.ownerMode === "existing" && !form.owner)}
            onCancel={() => onOpenChange?.(false)}
          >
            {t("postgres.db.create")}
          </FormActions>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
