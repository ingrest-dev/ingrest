import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import {
  createPgRole,
  updatePgRole,
  type PgCredentials,
  type PgDatabase,
  type PgRole,
} from "@/api/gen";
import { ErrorAlert } from "@/components/kit/alert";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldGroup,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import SearchMultiSelect from "@/components/SearchMultiSelect";

type Props = {
  instanceId: string;
  role?: PgRole | null;
  databases: PgDatabase[];
} & {
  open?: boolean;
  onOpenChange?: (value: boolean) => void;
  onCreated?: (creds: PgCredentials) => void;
};
export default function PgRoleDialog({
  instanceId,
  role = null,
  databases,
  open = false,
  onOpenChange,
  onCreated,
}: Props) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({
    name: "",
    login: true,
    createdb: false,
    limit: "",
    readOnly: [] as string[],
  });
  const { busy, errors, message, run, clear } = useSubmit();
  const editing = !!role;
  const targets = databases.filter((d) => !d.system);
  const [wasOpen, setWasOpen] = useState(open);
  if (open !== wasOpen) {
    setWasOpen(open);
    if (open) {
      const r = role;
      updateForm({
        name: r?.name ?? "",
        login: r?.login ?? true,
        createdb: r?.createdb ?? false,
        limit: r && r.connection_limit >= 0 ? String(r.connection_limit) : "",
        readOnly: [],
      });
      clear();
    }
  }
  async function submit() {
    const limit = form.limit.trim() === "" ? -1 : Number(form.limit);
    await run(async () => {
      if (editing) {
        await withSudo(() =>
          updatePgRole({
            path: {
              id: instanceId,
              role: role!.name,
            },
            body: {
              login: form.login,
              createdb: form.createdb,
              connection_limit: limit,
            },
          }),
        );
        notifySuccess(
          t("postgres.roles.saved", {
            name: role!.name,
          }),
        );
      } else {
        const { data } = await withSudo(() =>
          createPgRole({
            path: {
              id: instanceId,
            },
            body: {
              name: form.name.trim(),
              login: form.login,
              createdb: form.createdb,
              connection_limit: limit,
              read_only: form.readOnly,
            },
          }),
        );
        onCreated?.(data);
      }
      onOpenChange?.(false);
    });
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[520px]">
        <DialogHeader>
          <DialogTitle>
            {editing
              ? t("postgres.roles.editTitle", {
                  name: role?.name,
                })
              : t("postgres.roles.createTitle")}
          </DialogTitle>
          <DialogDescription>
            {editing ? t("postgres.roles.editHint") : t("postgres.roles.createHint")}
          </DialogDescription>
        </DialogHeader>
        <form
          id="pg-role"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <FieldGroup>
            {!editing ? (
              <Field data-invalid={!!errors.name}>
                <FieldLabel htmlFor="pg-role-name">{t("postgres.roles.name")}</FieldLabel>
                <Input
                  className="font-mono"
                  id="pg-role-name"
                  value={form.name}
                  onChange={(e) =>
                    updateForm((d) => {
                      d.name = e.target.value;
                    })
                  }
                  placeholder="readonly_bi"
                  autoComplete="off"
                />
                {errors.name ? <FieldError>{errors.name}</FieldError> : null}
              </Field>
            ) : null}
            <Field orientation="horizontal">
              <FieldContent>
                <FieldLabel htmlFor="pg-role-login">LOGIN</FieldLabel>
                <FieldDescription>{t("postgres.roles.loginHint")}</FieldDescription>
              </FieldContent>
              <Switch
                id="pg-role-login"
                checked={form.login}
                onCheckedChange={(v) =>
                  updateForm((d) => {
                    d.login = v;
                  })
                }
              />
            </Field>
            <Field orientation="horizontal">
              <FieldContent>
                <FieldLabel htmlFor="pg-role-createdb">CREATEDB</FieldLabel>
                <FieldDescription>{t("postgres.roles.createdbHint")}</FieldDescription>
              </FieldContent>
              <Switch
                id="pg-role-createdb"
                checked={form.createdb}
                onCheckedChange={(v) =>
                  updateForm((d) => {
                    d.createdb = v;
                  })
                }
              />
            </Field>
            <Field data-invalid={!!errors.connection_limit}>
              <FieldLabel htmlFor="pg-role-limit">{t("postgres.db.connLimit")}</FieldLabel>
              <Input
                className="font-mono"
                id="pg-role-limit"
                value={form.limit}
                onChange={(e) =>
                  updateForm((d) => {
                    d.limit = e.target.value;
                  })
                }
                inputMode="numeric"
                placeholder={t("postgres.db.noLimit")}
              />
              {errors.connection_limit ? <FieldError>{errors.connection_limit}</FieldError> : null}
            </Field>
            {!editing && targets.length ? (
              <Field data-invalid={!!errors.read_only}>
                <FieldLabel htmlFor="pr-readonly">{t("postgres.roles.readOnly")}</FieldLabel>
                <SearchMultiSelect
                  id="pr-readonly"
                  mono
                  options={targets.map((d) => ({ value: d.name, label: d.name }))}
                  value={form.readOnly}
                  onValueChange={(v) =>
                    updateForm((f) => {
                      f.readOnly = v;
                    })
                  }
                  placeholder={t("postgres.roles.readOnlyNone")}
                />
                <FieldDescription>{t("postgres.roles.readOnlyHint")}</FieldDescription>
                {errors.read_only ? <FieldError>{errors.read_only}</FieldError> : null}
              </Field>
            ) : null}
          </FieldGroup>
          {message ? <ErrorAlert className="mt-4">{message}</ErrorAlert> : null}
        </form>
        <DialogFooter>
          <FormActions
            form="pg-role"
            busy={busy}
            disabled={!editing && !form.name.trim()}
            onCancel={() => onOpenChange?.(false)}
          >
            {editing ? t("common.save") : t("postgres.roles.create")}
          </FormActions>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
