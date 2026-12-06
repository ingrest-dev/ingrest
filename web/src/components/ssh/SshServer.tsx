import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { useState } from "react";
import { TriangleAlert } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { updateSsh, type Settings } from "@/api/gen";
import FormFooter from "@/components/FormFooter";
import FormSection from "@/components/FormSection";
import { useSshFinishing } from "@/components/ssh/SshPendingBar";
import SegmentedControl from "@/components/SegmentedControl";
import { Alert, AlertDescription, ErrorAlert } from "@/components/kit/alert";
import { Checkbox } from "@/components/ui/checkbox";
import { FieldError } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import {
  describeError,
  formErrors as parseFormErrors,
  notifySuccess,
} from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";
import { TextLink } from "@/components/kit/text-button";
import { queries } from "@/queries";

type RootLogin = Settings["permit_root_login"];
type Family = Settings["address_family"];
const sameList = (a: string[], b: string[]) => {
  const sorted = [...b].sort();
  return a.length === b.length && [...a].sort().every((x, i) => x === sorted[i]);
};
const fitsFamily = (address: string, family: Family) =>
  family === "any" || (family === "ipv4") === !address.includes(":");
type Props = Record<string, never>;
export default function SshServer(_props: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery(queries.ssh());
  const [form, updateForm] = useImmer({
    port: 22,
    passwordAuth: true,
    rootLogin: "prohibit-password" as RootLogin,
    family: "any" as Family,
    addresses: [] as string[],
  });
  const [formErrors, setFormErrors] = useState<Record<string, string>>({});
  const [formError, setFormError] = useState("");
  const [busy, setBusy] = useState("");
  const finishing = useSshFinishing();
  const available = !!status.data?.available;
  const rootOptions = (["prohibit-password", "yes", "no"] as RootLogin[]).map((v) => ({
    value: v,
    label: t(`ssh.root.${v}`),
  }));
  function reset() {
    const s = status.data?.settings;
    if (!s) return;
    updateForm((d) => {
      Object.assign(d, {
        port: s.port,
        passwordAuth: s.password_auth,
        rootLogin: s.permit_root_login,
        family: s.address_family,
        addresses: [...s.listen_addresses],
      });
    });
    setFormErrors({});
    setFormError("");
  }
  const [seen, setSeen] = useState<Settings | undefined>(undefined);
  if (seen !== status.data?.settings) {
    setSeen(status.data?.settings);
    reset();
  }
  const pending = status.data?.pending;
  const current = status.data?.settings;
  const portChanging = !!current && !pending && Number(form.port) !== current.port;
  const listenChanging =
    !!current &&
    !pending &&
    (portChanging ||
      form.family !== current.address_family ||
      !sameList(form.addresses, current.listen_addresses));
  const familyOptions = (["any", "ipv4", "ipv6"] as Family[]).map((v) => ({
    value: v,
    label: t(`ssh.family.${v}`),
  }));
  const onHost = (status.data?.interfaces ?? []).flatMap((i) =>
    i.addresses.map((a) => ({ address: a.address, interface: i.name, gone: false })),
  );
  const hostAddresses = [
    ...onHost,
    ...(status.data?.settings.listen_addresses ?? [])
      .filter((a) => !onHost.some((h) => h.address === a))
      .map((address) => ({ address, interface: "", gone: true })),
  ].filter((a) => fitsFamily(a.address, form.family));
  function setFamily(family: Family) {
    updateForm((d) => {
      d.family = family;
      d.addresses = d.addresses.filter((a) => fitsFamily(a, family));
    });
  }
  function toggleAddress(address: string, on: boolean) {
    updateForm((d) => {
      d.addresses = d.addresses.filter((a) => a !== address);
      if (on) d.addresses.push(address);
    });
  }
  const dirty = (() => {
    const s = status.data?.settings;
    return (
      !!s &&
      (s.port !== Number(form.port) ||
        s.password_auth !== form.passwordAuth ||
        s.permit_root_login !== form.rootLogin ||
        s.address_family !== form.family ||
        !sameList(s.listen_addresses, form.addresses))
    );
  })();
  async function save() {
    setBusy("save");
    setFormErrors({});
    setFormError("");
    try {
      await withSudo(() =>
        updateSsh({
          body: {
            port: Number(form.port),
            listen_addresses: form.addresses,
            address_family: form.family,
            password_auth: form.passwordAuth,
            permit_root_login: form.rootLogin,
          },
        }),
      );
      notifySuccess(t("ssh.saved"));
      await qc.invalidateQueries({
        queryKey: ["ssh"],
      });
      await qc.invalidateQueries({
        queryKey: ["firewall"],
      });
    } catch (err) {
      const fe = parseFormErrors(err, [
        "port",
        "listen_addresses",
        "address_family",
        "permit_root_login",
        "password_auth",
      ]);
      setFormErrors(fe.fields);
      setFormError(fe.message);
    } finally {
      setBusy("");
    }
  }
  return (
    <>
      {status.isPending ? (
        <Skeleton className="h-64 rounded-lg" />
      ) : status.isError ? (
        <ErrorAlert>{describeError(status.error)}</ErrorAlert>
      ) : (
        <>
          {!available ? (
            <Alert variant="warning">
              <TriangleAlert />
              <AlertDescription>{status.data?.error || t("ssh.unavailable")}</AlertDescription>
            </Alert>
          ) : null}
          <FormSection
            title={t("ssh.server")}
            bodyClass="gap-0 p-0"
            description={
              <>
                {t("ssh.serverHint")} {status.data?.managed ? t("ssh.managed") : t("ssh.unmanaged")}
                .
              </>
            }
            footer={
              <FormFooter form="ssh-settings" dirty={dirty && available} busy={!!busy || finishing}>
                {formError ? <span className="text-destructive-fg">{formError}</span> : null}
              </FormFooter>
            }
          >
            <form
              id="ssh-settings"
              onSubmit={(e) => {
                e.preventDefault();
                void save();
              }}
              className="contents"
            >
              <fieldset disabled={!available || !!pending} className="flex flex-col divide-y">
                <div className="flex flex-col gap-3 px-4 py-4">
                  <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2">
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <label htmlFor="ssh-port" className="text-sm font-medium">
                        {t("ssh.port")}
                      </label>
                      <span className="text-muted-foreground text-sm">
                        {t("ssh.portHint", {
                          ports: status.data?.ports.join(", ") || "—",
                        })}
                      </span>
                    </div>
                    <Input
                      id="ssh-port"
                      value={form.port}
                      onChange={(e) =>
                        updateForm((d) => {
                          d.port = Number(e.target.value);
                        })
                      }
                      type="number"
                      min={1}
                      max={65535}
                      required
                      aria-invalid={!!formErrors.port || undefined}
                      className="w-28 font-mono"
                    />
                  </div>
                  {formErrors.port ? <FieldError>{formErrors.port}</FieldError> : null}
                </div>
                <div className="flex flex-col gap-3 px-4 py-4">
                  <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2">
                    <div className="flex min-w-0 flex-col gap-0.5">
                      <span className="text-sm font-medium">{t("ssh.listen")}</span>
                      <span className="text-muted-foreground text-sm">{t("ssh.listenHint")}</span>
                    </div>
                    <SegmentedControl
                      value={form.family}
                      onValueChange={setFamily}
                      options={familyOptions}
                      disabled={!available}
                    />
                  </div>
                  {formErrors.address_family ? (
                    <FieldError>{formErrors.address_family}</FieldError>
                  ) : null}
                  <div className="flex flex-col gap-2" data-slot="ssh-addresses">
                    <label className="flex items-center gap-2 text-sm">
                      <Checkbox
                        checked={!form.addresses.length}
                        disabled={!form.addresses.length}
                        onCheckedChange={(v) => {
                          if (v)
                            updateForm((d) => {
                              d.addresses = [];
                            });
                        }}
                      />
                      {t("ssh.allAddresses")}
                    </label>
                    {hostAddresses.map((a) => (
                      <label key={a.address} className="flex min-w-0 items-center gap-2 text-sm">
                        <Checkbox
                          checked={form.addresses.includes(a.address)}
                          onCheckedChange={(v) => {
                            toggleAddress(a.address, v);
                          }}
                        />
                        <span className="truncate font-mono">{a.address}</span>
                        <span className="text-muted-foreground">
                          {a.gone ? t("ssh.addressGone") : a.interface}
                        </span>
                      </label>
                    ))}
                  </div>
                  {formErrors.listen_addresses ? (
                    <FieldError>{formErrors.listen_addresses}</FieldError>
                  ) : null}
                  {listenChanging ? (
                    <Alert variant="warning">
                      <TriangleAlert />
                      <AlertDescription className="text-pretty">
                        {portChanging
                          ? t("ssh.portChange", { port: current?.port })
                          : t("ssh.listenChange")}
                      </AlertDescription>
                    </Alert>
                  ) : null}
                </div>
                <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2 px-4 py-4">
                  <div className="flex min-w-0 flex-col gap-0.5">
                    <span className="text-sm font-medium">{t("ssh.rootLogin")}</span>
                    <span className="text-muted-foreground text-sm">
                      {t("ssh.rootHint")}{" "}
                      <TextLink to="/terminal#users">{t("ssh.rootUsers")}</TextLink>
                    </span>
                  </div>
                  <SegmentedControl
                    value={form.rootLogin}
                    onValueChange={(v) =>
                      updateForm((d) => {
                        d.rootLogin = v;
                      })
                    }
                    options={rootOptions}
                    disabled={!available}
                  />
                  {formErrors.permit_root_login ? (
                    <FieldError className="basis-full">{formErrors.permit_root_login}</FieldError>
                  ) : null}
                </div>
                <div className="flex flex-wrap items-center justify-between gap-x-6 gap-y-2 px-4 py-4">
                  <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                    <label htmlFor="ssh-password" className="text-sm font-medium">
                      {t("ssh.passwordAuth")}
                    </label>
                    <span className="text-muted-foreground text-sm text-pretty">
                      {t("ssh.passwordAuthHint")}
                    </span>
                  </div>
                  <Switch
                    id="ssh-password"
                    checked={form.passwordAuth}
                    onCheckedChange={(v) =>
                      updateForm((d) => {
                        d.passwordAuth = v;
                      })
                    }
                    disabled={!available}
                  />
                  {formErrors.password_auth ? (
                    <FieldError className="basis-full">{formErrors.password_auth}</FieldError>
                  ) : null}
                </div>
              </fieldset>
            </form>
          </FormSection>
        </>
      )}
    </>
  );
}
