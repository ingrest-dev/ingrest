import EmptyRow from "@/components/EmptyRow";
import { useTranslation } from "react-i18next";
import { Plus, Trash2 } from "lucide-react";
import FormSection from "@/components/FormSection";
import AccessRules from "@/components/sites/AccessRules";
import ProtectedPaths from "@/components/sites/ProtectedPaths";
import { produce } from "immer";
import type { Spec } from "@/api/gen";
import { useSiteEditor } from "@/components/sites/editor";
import { Button } from "@/components/ui/button";
import { Field, FieldContent, FieldDescription, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";

export default function SiteAccess() {
  const { t } = useTranslation();
  const { site, draft, setDraft, errors } = useSiteEditor();
  const spec = draft.spec;
  const users = spec.auth_users ?? [];
  const saved = new Set((site.spec.auth_users ?? []).map((u) => u.name));
  const update = (fn: (s: Spec) => void) =>
    setDraft(
      produce((d) => {
        fn(d.spec);
      }),
    );
  const enabled = !!spec.access;
  const setEnabled = (v: boolean) =>
    update((s) => {
      s.access = v ? {} : undefined;
    });
  function addUser() {
    update((s) => {
      s.auth_users = [...(s.auth_users ?? []), { name: "", password: "" }];
    });
  }
  function removeUser(i: number) {
    update((s) => {
      const next = (s.auth_users ?? []).filter((_, j) => j !== i);
      s.auth_users = next.length ? next : undefined;
      if (next.length) return;
      if (s.access?.auth) s.access.auth = undefined;
      for (const l of s.locations ?? []) if (l.access?.auth) l.access.auth = undefined;
    });
  }
  function setUser(i: number, key: "name" | "password", v: string) {
    update((s) => {
      s.auth_users![i]![key] = v;
    });
  }
  function err(path: string) {
    return errors[path];
  }
  const locationsWithAccess = (spec.locations ?? [])
    .filter((l) => l.access && l.action !== "inherit")
    .map((l) => l.path);
  return (
    <>
      <FormSection title={t("sites.acl.title")} description={t("sites.acl.hint")} bodyClass="gap-5">
        <Field orientation="horizontal">
          <FieldContent>
            <FieldLabel htmlFor="a-on">{t("sites.acl.enabled")}</FieldLabel>
            <FieldDescription>{t("sites.acl.enabledHint")}</FieldDescription>
          </FieldContent>
          <Switch id="a-on" checked={enabled} onCheckedChange={setEnabled} />
        </Field>
        {spec.access && (
          <AccessRules
            value={spec.access}
            onValueChange={(v) =>
              update((s) => {
                s.access = v;
              })
            }
            errorPrefix="spec.access"
            errors={errors}
            users={users.length}
          />
        )}
        {locationsWithAccess.length > 0 && (
          <p className="text-muted-foreground text-sm">
            {t("sites.acl.locationOverrides", {
              list: locationsWithAccess.join(", "),
            })}
          </p>
        )}
      </FormSection>
      <FormSection
        title={t("sites.acl.users")}
        description={t("sites.acl.usersHint")}
        bodyClass="gap-2"
        action={
          <Button variant="outline" onClick={addUser}>
            <Plus />
            {t("sites.acl.addUser")}
          </Button>
        }
      >
        {!users.length && <EmptyRow className="py-4">{t("sites.acl.noUsers")}</EmptyRow>}
        {users.map((u, i) => (
          <div key={i} className="flex flex-col gap-1">
            <div className="flex items-center gap-2">
              <Input
                value={u.name}
                onChange={(e) => setUser(i, "name", e.target.value)}
                placeholder={t("sites.acl.userName")}
                autoComplete="off"
                aria-label={t("sites.acl.userName")}
                aria-invalid={!!err(`spec.auth_users[${i}].name`) || undefined}
                className="w-40 font-mono"
              />
              <Input
                value={u.password ?? ""}
                onChange={(e) => setUser(i, "password", e.target.value)}
                type="password"
                autoComplete="new-password"
                placeholder={
                  saved.has(u.name) ? t("sites.acl.passwordKeep") : t("sites.acl.password")
                }
                aria-label={t("sites.acl.password")}
                aria-invalid={!!err(`spec.auth_users[${i}].password`) || undefined}
                className="min-w-0 flex-1"
              />
              <Button
                variant="ghost"
                size="icon"
                title={t("common.delete")}
                onClick={() => {
                  removeUser(i);
                }}
              >
                <Trash2 />
              </Button>
            </div>
            {(err(`spec.auth_users[${i}].name`) || err(`spec.auth_users[${i}].password`)) && (
              <p className="text-destructive text-sm">
                {err(`spec.auth_users[${i}].name`) || err(`spec.auth_users[${i}].password`)}
              </p>
            )}
          </div>
        ))}
      </FormSection>
      <ProtectedPaths />
    </>
  );
}
