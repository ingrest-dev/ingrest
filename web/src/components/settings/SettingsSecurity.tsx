import { useTranslation } from "react-i18next";
import { useState } from "react";
import FormActions from "@/components/FormActions";
import { useImmer } from "use-immer";
import { cn } from "@/lib/utils";
import SettingRow from "@/components/SettingRow";
import { KeyRound, Pencil, Plus, Trash2 } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  beginPasskeyRegistration,
  beginTotpReplace,
  changePassword,
  deletePasskey,
  disableTotp,
  finishPasskeyRegistration,
  finishTotpReplace,
  listPasskeys,
  regenerateRecoveryCodes,
  renamePasskey,
  type PasskeyItem,
  type TotpBeginOutBody,
} from "@/api/gen";
import ConfirmDialog from "@/components/ConfirmDialog";
import EmptyRow from "@/components/EmptyRow";
import FormSection from "@/components/FormSection";
import ListCard from "@/components/ListCard";
import PasswordInput from "@/components/PasswordInput";
import RecoveryCodes from "@/components/RecoveryCodes";
import TotpEnroll from "@/components/TotpEnroll";
import { ErrorAlert } from "@/components/kit/alert";
import { Badge, type BadgeVariant } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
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
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { formatRelative } from "@/composables/datetime";
import { duration } from "./ua";
import { describeError, fieldErrors, notifyError, notifySuccess } from "@/composables/feedback";
import { passkeyRegistration } from "@/composables/passkey";
import { isSudoCanceled, withSudo } from "@/composables/sudo";
import { RouterLink } from "@/lib/nav";
import { queries } from "@/queries";
import { onPasskeyOrigin, refreshSession } from "@/session";

type Props = Record<string, never>;
export default function SettingsSecurity(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const account = useQuery(queries.account());
  const passkeys = useQuery({
    queryKey: ["passkeys"],
    queryFn: async () => (await listPasskeys()).data.items,
  });
  const [busy, setBusy] = useState("");
  const [pkDialog, setPkDialog] = useState<"add" | PasskeyItem | null>(null);
  const [pkName, setPkName] = useState("");
  const [pkError, setPkError] = useState("");
  const [pkDelete, setPkDelete] = useState<PasskeyItem | null>(null);
  const [totpOff, setTotpOff] = useState(false);
  const [totp, setTotp] = useState<TotpBeginOutBody | null>(null);
  const [totpError, setTotpError] = useState("");
  const [codes, setCodes] = useState<string[]>([]);
  const [pwOpen, setPwOpen] = useState(false);
  const [pw, updatePw] = useImmer({
    current: "",
    next: "",
    revokeApi: false,
  });
  const [pwErrors, setPwErrors] = useState<Record<string, string>>({});
  const a = account.data;
  const used = 10 - (a?.recovery_codes_left ?? 10);
  const totpOn = !!a?.totp_enabled;
  const pkDomain = a?.passkey_domain ?? "";
  const pkOrigins = a?.passkey_origins ?? [];
  const pkHere = !!a?.passkeys_enabled && onPasskeyOrigin(pkOrigins);
  const access = useQuery({ ...queries.panelAccess(), enabled: !!a?.passkeys_enabled && !pkHere });
  const pkURL =
    access.data?.urls.find((u) => onPasskeyOrigin(pkOrigins, new URL(u).origin)) ??
    (pkOrigins[0] ?? `https://${pkDomain}`).replace(/\/$/, "") + (access.data?.entry_path ?? "");
  const rows: {
    key: string;
    label: string;
    sub: string;
    badge?: string;
    tone?: string;
    action?: string;
    run?: () => void | Promise<void>;
    extra?: { key: string; label: string; run: () => void };
  }[] = [
    {
      key: "totp",
      label: t("settings.security.totp"),
      sub: totpOn ? t("settings.security.totpHint") : t("settings.security.totpOffHint"),
      badge: totpOn ? t("settings.security.on") : t("settings.security.off"),
      tone: totpOn ? "success" : "warning",
      action: totpOn ? t("settings.security.reconfigure") : t("settings.security.enable"),
      run: startTotp,
      extra: totpOn
        ? {
            key: "totp-off",
            label: t("settings.security.disable"),
            run: () => {
              setTotpOff(true);
            },
          }
        : undefined,
    },
    ...(totpOn
      ? [
          {
            key: "codes",
            label: t("settings.security.codes"),
            sub: t("settings.security.codesLeft", { n: a?.recovery_codes_left ?? 0, total: 10 }),
            badge: used > 0 ? t("settings.security.codesUsed", { n: used }) : "",
            tone: (a?.recovery_codes_left ?? 10) <= 3 ? "destructive" : "warning",
            action: t("settings.security.regenerate"),
            run: newCodes,
          },
        ]
      : []),
    {
      key: "password",
      label: t("settings.security.password"),
      sub: t("settings.security.passwordHint"),
      action: t("settings.security.change"),
      run: openPassword,
    },
    {
      key: "sudo",
      label: t("settings.security.sudo"),
      sub: t("settings.security.sudoHint", { d: duration(a?.sudo_timeout) }),
    },
  ];
  const badgeVariant: Record<string, BadgeVariant> = {
    success: "success",
    warning: "warning",
    destructive: "danger",
  };
  async function run(key: string, fn: () => Promise<void>) {
    setBusy(key);
    try {
      await fn();
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy("");
    }
  }
  function openPasskey(item: PasskeyItem | "add") {
    setPkDialog(item);
    setPkName(item === "add" ? "" : item.name);
    setPkError("");
  }
  async function savePasskey() {
    const target = pkDialog;
    if (!target) return;
    setBusy("passkey");
    setPkError("");
    try {
      if (target === "add") {
        const { data: begin } = await withSudo(() => beginPasskeyRegistration());
        const credential = await passkeyRegistration(begin.options);
        await finishPasskeyRegistration({
          body: {
            challenge: begin.challenge,
            name: pkName.trim(),
            credential,
          },
        });
        notifySuccess(t("settings.security.passkeyAdded"));
      } else {
        await renamePasskey({
          path: {
            id: target.id,
          },
          body: {
            name: pkName.trim(),
          },
        });
        notifySuccess(t("common.saved"));
      }
      setPkDialog(null);
      await Promise.all([
        qc.invalidateQueries({ queryKey: ["passkeys"] }),
        qc.invalidateQueries({ queryKey: ["account"] }),
        refreshSession(),
      ]);
    } catch (err) {
      setPkError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  function removePasskey() {
    const pk = pkDelete;
    if (!pk) return;
    void run("pk-delete", async () => {
      await withSudo(() =>
        deletePasskey({
          path: {
            id: pk.id,
          },
        }),
      );
      setPkDelete(null);
      notifySuccess(t("common.deleted"));
      await Promise.all([
        qc.invalidateQueries({ queryKey: ["passkeys"] }),
        qc.invalidateQueries({ queryKey: ["account"] }),
        refreshSession(),
      ]);
    });
  }
  function startTotp() {
    return run("totp", async () => {
      setTotpError("");
      setTotp((await withSudo(() => beginTotpReplace())).data);
    });
  }
  async function finishTotp(code: string) {
    if (!totp) return;
    setBusy("totp-finish");
    setTotpError("");
    try {
      const { data } = await finishTotpReplace({
        body: {
          challenge: totp.challenge,
          code,
        },
      });
      setTotp(null);
      if (data.recovery_codes?.length) setCodes(data.recovery_codes);
      notifySuccess(
        totpOn ? t("settings.security.totpReplaced") : t("settings.security.totpEnabled"),
      );
      await Promise.all([
        qc.invalidateQueries({ queryKey: ["account"] }),
        qc.invalidateQueries({ queryKey: ["trusted-devices"] }),
        refreshSession(),
      ]);
    } catch (err) {
      setTotpError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  function turnTotpOff() {
    return run("totp-off", async () => {
      await withSudo(() => disableTotp());
      setTotpOff(false);
      setCodes([]);
      notifySuccess(t("settings.security.totpDisabled"));
      await Promise.all([
        qc.invalidateQueries({ queryKey: ["account"] }),
        qc.invalidateQueries({ queryKey: ["trusted-devices"] }),
        refreshSession(),
      ]);
    });
  }
  function newCodes() {
    return run("codes", async () => {
      setCodes((await withSudo(() => regenerateRecoveryCodes())).data.recovery_codes);
      await qc.invalidateQueries({
        queryKey: ["account"],
      });
    });
  }
  function openPassword() {
    updatePw((d) => {
      Object.assign(d, {
        current: "",
        next: "",
        revokeApi: false,
      });
    });
    setPwErrors({});
    setPwOpen(true);
  }
  async function savePassword() {
    setBusy("password");
    setPwErrors({});
    try {
      await withSudo(() =>
        changePassword({
          body: {
            current: pw.current,
            new: pw.next,
            revoke_api: pw.revokeApi,
          },
        }),
      );
      setPwOpen(false);
      notifySuccess(t("settings.security.passwordChanged"));
      await Promise.all([
        qc.invalidateQueries({
          queryKey: ["sessions"],
        }),
        qc.invalidateQueries({
          queryKey: ["trusted-devices"],
        }),
        qc.invalidateQueries({
          queryKey: ["tokens"],
        }),
        qc.invalidateQueries({
          queryKey: ["oauth-grants"],
        }),
      ]);
    } catch (err) {
      if (isSudoCanceled(err)) return;
      const fe = fieldErrors(err);
      setPwErrors(
        Object.keys(fe.fields).length
          ? fe.fields
          : {
              current: fe.message,
            },
      );
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      <ListCard
        title={t("settings.security.passkeys")}
        description={
          <span className={cn(!a && "invisible", a && !pkHere && "text-warning-fg")}>
            {!a || pkHere ? (
              t("settings.security.passkeysHint")
            ) : !a.passkeys_enabled ? (
              <>
                {a.passkeys > 0 && !totpOn
                  ? t("settings.security.passkeysFallback")
                  : t("settings.security.passkeysNoDomain")}{" "}
                <RouterLink to="/settings#panel" className="underline underline-offset-2">
                  {t("settings.security.passkeysDomainLink")}
                </RouterLink>
              </>
            ) : (
              <>
                {t("settings.security.passkeysOtherHost")}{" "}
                <a href={pkURL} className="font-mono underline underline-offset-2">
                  {new URL(pkURL).host}
                </a>
              </>
            )}
          </span>
        }
        action={
          <Button
            variant="outline"
            disabled={!pkHere}
            onClick={() => {
              openPasskey("add");
            }}
          >
            <Plus />
            {t("settings.security.add")}
          </Button>
        }
      >
        {passkeys.isPending && a?.passkeys === 0 ? (
          <EmptyRow>{t("settings.security.noPasskeys")}</EmptyRow>
        ) : passkeys.isPending ? (
          <div data-slot="passkeys-loading" className="divide-y">
            {Array.from({ length: Math.max(1, a?.passkeys ?? 1) }, (_, i) => (
              <div key={i} className="px-4 py-3">
                <Skeleton className="h-9.5" />
              </div>
            ))}
          </div>
        ) : passkeys.isError ? (
          <ErrorAlert className="m-4 w-auto">{describeError(passkeys.error)}</ErrorAlert>
        ) : (
          <div className="divide-y">
            {passkeys.data.map((pk) => (
              <div key={pk.id} className="flex items-center gap-3 px-4 py-3">
                <KeyRound className="text-foreground/80 size-4 shrink-0" />
                <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                  <span className="truncate text-sm font-medium">
                    {pk.name || t("settings.security.passkeyUnnamed")}
                  </span>
                  <span className="text-muted-foreground truncate text-xs">
                    {t("settings.security.passkeyMeta", {
                      created: formatRelative(pk.created_at),
                      used: pk.last_used_at
                        ? formatRelative(pk.last_used_at)
                        : t("settings.security.neverUsed"),
                    })}
                  </span>
                </div>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={t("common.edit")}
                  onClick={() => {
                    openPasskey(pk);
                  }}
                >
                  <Pencil />
                </Button>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={t("common.delete")}
                  onClick={() => {
                    setPkDelete(pk);
                  }}
                >
                  <Trash2 />
                </Button>
              </div>
            ))}
            {!passkeys.data?.length ? (
              <EmptyRow>{t("settings.security.noPasskeys")}</EmptyRow>
            ) : null}
          </div>
        )}
      </ListCard>
      <ListCard className="divide-y">
        {rows.map((r) => (
          <SettingRow
            key={r.key}
            label={
              <span className="flex items-center gap-2">
                {r.label}
                {r.badge ? (
                  <Badge variant={badgeVariant[r.tone ?? "warning"]}>{r.badge}</Badge>
                ) : null}
              </span>
            }
            hint={r.sub}
          >
            {r.extra || r.run ? (
              <div className="flex flex-wrap gap-2">
                {r.extra ? (
                  <Button variant="ghost" onClick={r.extra.run}>
                    {r.extra.label}
                  </Button>
                ) : null}
                {r.run ? (
                  <Button variant="outline" disabled={busy === r.key} onClick={r.run}>
                    {busy === r.key ? <Spinner /> : null}
                    {r.action}
                  </Button>
                ) : null}
              </div>
            ) : null}
          </SettingRow>
        ))}
      </ListCard>
      {codes.length ? (
        <FormSection
          title={t("settings.security.newCodes")}
          description={t("settings.security.newCodesHint")}
        >
          <RecoveryCodes
            codes={codes}
            hint={false}
            onDone={() => {
              setCodes([]);
            }}
          />
        </FormSection>
      ) : null}
      <Dialog
        open={!!pkDialog}
        onOpenChange={(v) => {
          if (!v) setPkDialog(null);
        }}
      >
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>
              {pkDialog === "add"
                ? t("settings.security.addPasskey")
                : t("settings.security.renamePasskey")}
            </DialogTitle>
            {pkDialog === "add" ? (
              <DialogDescription>{t("settings.security.addPasskeyHint")}</DialogDescription>
            ) : null}
          </DialogHeader>
          <form
            id="settings-passkey"
            onSubmit={(e) => {
              e.preventDefault();
              void savePasskey();
            }}
          >
            <Field data-invalid={!!pkError || undefined}>
              <FieldLabel htmlFor="pk-name">{t("settings.security.passkeyName")}</FieldLabel>
              <Input
                id="pk-name"
                value={pkName}
                onChange={(e) => setPkName(e.target.value)}
                maxLength={64}
                required={pkDialog !== "add"}
                placeholder={t("settings.security.passkeyPlaceholder")}
              />
              {pkError ? <FieldError>{pkError}</FieldError> : null}
            </Field>
          </form>
          <DialogFooter>
            <FormActions
              form="settings-passkey"
              busy={busy === "passkey"}
              onCancel={() => setPkDialog(null)}
            >
              {pkDialog === "add" ? t("common.continue") : t("common.save")}
            </FormActions>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <Dialog
        open={!!totp}
        onOpenChange={(v) => {
          if (!v) setTotp(null);
        }}
      >
        <DialogContent className="sm:max-w-sm">
          <DialogHeader>
            <DialogTitle>
              {totpOn ? t("settings.security.totpTitle") : t("settings.security.totpEnableTitle")}
            </DialogTitle>
            <DialogDescription>
              {totpOn
                ? t("settings.security.totpDialogHint")
                : t("settings.security.totpEnableHint")}
            </DialogDescription>
          </DialogHeader>
          {totp ? (
            <TotpEnroll
              secret={totp.totp_secret}
              uri={totp.totp_uri}
              busy={busy === "totp-finish"}
              error={totpError}
              hint={false}
              onSubmit={finishTotp}
            />
          ) : null}
        </DialogContent>
      </Dialog>
      <Dialog open={pwOpen} onOpenChange={setPwOpen}>
        <DialogContent className="sm:max-w-md">
          <DialogHeader>
            <DialogTitle>{t("settings.security.passwordTitle")}</DialogTitle>
            <DialogDescription>{t("settings.security.passwordDialogHint")}</DialogDescription>
          </DialogHeader>
          <form
            id="settings-password"
            onSubmit={(e) => {
              e.preventDefault();
              void savePassword();
            }}
          >
            <input type="text" autoComplete="username" value={a?.username ?? ""} hidden readOnly />
            <FieldGroup className="gap-4">
              <Field data-invalid={!!pwErrors.current || undefined}>
                <FieldLabel htmlFor="pw-current">
                  {t("settings.security.currentPassword")}
                </FieldLabel>
                <PasswordInput
                  id="pw-current"
                  value={pw.current}
                  onValueChange={(v) =>
                    updatePw((d) => {
                      d.current = v;
                    })
                  }
                  autoComplete="current-password"
                  required
                />
                {pwErrors.current ? <FieldError>{pwErrors.current}</FieldError> : null}
              </Field>
              <Field data-invalid={!!pwErrors.new || undefined}>
                <FieldLabel htmlFor="pw-new">{t("settings.security.newPassword")}</FieldLabel>
                <PasswordInput
                  id="pw-new"
                  value={pw.next}
                  onValueChange={(v) =>
                    updatePw((d) => {
                      d.next = v;
                    })
                  }
                  autoComplete="new-password"
                  minLength={12}
                  maxLength={256}
                  required
                />
                <FieldDescription>{t("auth.passwordHint")}</FieldDescription>
                {pwErrors.new ? <FieldError>{pwErrors.new}</FieldError> : null}
              </Field>
              <Field orientation="horizontal" className="items-start">
                <Switch
                  id="pw-revoke"
                  checked={pw.revokeApi}
                  onCheckedChange={(v) =>
                    updatePw((d) => {
                      d.revokeApi = v;
                    })
                  }
                />
                <div className="flex flex-col gap-0.5">
                  <FieldLabel htmlFor="pw-revoke">{t("settings.security.revokeApi")}</FieldLabel>
                  <FieldDescription>{t("settings.security.revokeApiHint")}</FieldDescription>
                </div>
              </Field>
            </FieldGroup>
          </form>
          <DialogFooter>
            <FormActions
              form="settings-password"
              busy={busy === "password"}
              onCancel={() => setPwOpen(false)}
            >
              {t("settings.security.change")}
            </FormActions>
          </DialogFooter>
        </DialogContent>
      </Dialog>
      <ConfirmDialog
        open={totpOff}
        busy={busy === "totp-off"}
        title={t("settings.security.disableTotp")}
        message={t("settings.security.disableTotpConfirm")}
        action={t("settings.security.disable")}
        onOpenChange={setTotpOff}
        onConfirm={turnTotpOff}
      />
      <ConfirmDialog
        open={!!pkDelete}
        busy={busy === "pk-delete"}
        title={t("settings.security.deletePasskey")}
        message={t("settings.security.deletePasskeyConfirm", {
          name: pkDelete?.name || t("settings.security.passkeyUnnamed"),
        })}
        action={t("common.delete")}
        onOpenChange={(v) => {
          if (!v) setPkDelete(null);
        }}
        onConfirm={removePasskey}
      />
    </>
  );
}
