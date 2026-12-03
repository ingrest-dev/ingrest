import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { changeUsername } from "@/api/gen";
import FormSection from "@/components/FormSection";
import { Button } from "@/components/ui/button";
import { Field, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Spinner } from "@/components/kit/spinner";
import { datePref, hourPref, type DatePref, type HourPref } from "@/composables/datetime";
import { useStore } from "@/lib/store";
import { notifySuccess } from "@/composables/feedback";
import { useSubmit } from "@/composables/submit";
import { withSudo } from "@/composables/sudo";
import { setLocale } from "@/i18n";
import LanguageSelect from "@/components/LanguageSelect";
import ThemeSelect from "@/components/ThemeSelect";
import { queries } from "@/queries";

type Props = Record<string, never>;
export default function SettingsProfile(_props: Props) {
  const { t, i18n } = useTranslation();
  const locale = i18n.language === "ru" ? "ru" : "en";
  const qc = useQueryClient();
  const hours = useStore(hourPref);
  const dates = useStore(datePref);
  const account = useQuery(queries.account());
  const remote = account.data?.username;
  const [username, setUsername] = useState(remote ?? "");
  const [prevRemote, setPrevRemote] = useState(remote);
  const { busy, errors, message, run, clear } = useSubmit({ known: ["username"] });
  const error = errors.username || message;
  if (remote !== prevRemote) {
    setPrevRemote(remote);
    if (remote) setUsername(remote);
  }
  const dirty = !!account.data && username.trim() !== account.data.username;
  const initials = (account.data?.username ?? "").slice(0, 2).toUpperCase();
  async function save() {
    await run(async () => {
      await withSudo(() =>
        changeUsername({
          body: {
            username: username.trim(),
          },
        }),
      );
      notifySuccess(t("settings.profile.saved"));
      await qc.invalidateQueries({
        queryKey: ["account"],
      });
    });
  }
  return (
    <FormSection
      title={t("settings.profile.title")}
      description={t("settings.profile.hint")}
      footer={
        <div className="flex justify-end gap-2 border-t px-4 py-3">
          <Button type="submit" form="settings-profile" disabled={!dirty || busy}>
            {busy ? <Spinner /> : null}
            {t("common.save")}
          </Button>
        </div>
      }
    >
      <form
        id="settings-profile"
        onSubmit={(e) => {
          e.preventDefault();
          void save();
        }}
        className="flex flex-col gap-4"
      >
        <div className="flex items-center gap-3.5">
          <span className="bg-muted flex size-14 items-center justify-center rounded-xl text-lg font-semibold">
            {initials}
          </span>
          <span className="flex flex-col gap-0.5">
            <span className="font-medium">{account.data?.username}</span>
            <span className="text-muted-foreground text-xs">{t("shell.owner")}</span>
          </span>
        </div>
        <div className="grid grid-cols-[repeat(auto-fit,minmax(220px,1fr))] gap-3.5">
          <Field data-invalid={!!error || undefined} className="gap-1.5">
            <FieldLabel htmlFor="profile-username" className="text-sm">
              {t("settings.profile.username")}
            </FieldLabel>
            <Input
              id="profile-username"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              minLength={3}
              maxLength={64}
              required
              autoComplete="username"
              aria-invalid={!!error}
              onInput={clear}
            />
            {error ? <FieldError>{error}</FieldError> : null}
          </Field>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="profile-locale" className="text-sm">
              {t("nav.language")}
            </FieldLabel>
            <LanguageSelect
              id="profile-locale"
              className="w-full"
              value={locale}
              onValueChange={(v) => void setLocale(v)}
            />
          </Field>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="profile-hours" className="text-sm">
              {t("settings.profile.timeFormat")}
            </FieldLabel>
            <Select value={hours} onValueChange={(v) => hourPref.set(v as HourPref)}>
              <SelectTrigger id="profile-hours" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="24">{t("settings.profile.hours24")}</SelectItem>
                <SelectItem value="12">{t("settings.profile.hours12")}</SelectItem>
              </SelectContent>
            </Select>
          </Field>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="profile-dates" className="text-sm">
              {t("settings.profile.dateFormat")}
            </FieldLabel>
            <Select value={dates} onValueChange={(v) => datePref.set(v as DatePref)}>
              <SelectTrigger id="profile-dates" className="w-full">
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="auto">{t("settings.profile.dateAuto")}</SelectItem>
                <SelectItem value="dmy">31.12.2026</SelectItem>
                <SelectItem value="ymd">2026-12-31</SelectItem>
                <SelectItem value="mdy">12/31/2026</SelectItem>
              </SelectContent>
            </Select>
          </Field>
          <Field className="gap-1.5">
            <FieldLabel htmlFor="profile-theme" className="text-sm">
              {t("nav.theme")}
            </FieldLabel>
            <ThemeSelect id="profile-theme" className="w-full" />
          </Field>
        </div>
        <span className="text-muted-foreground text-sm">{t("settings.profile.localHint")}</span>
      </form>
    </FormSection>
  );
}
