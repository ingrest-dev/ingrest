import { useTranslation } from "react-i18next";
import { CircleAlert, CircleCheck, Copy, RefreshCw } from "lucide-react";
import { RouterLink } from "@/lib/nav";
import SegmentedControl from "@/components/SegmentedControl";
import GitHubAppPanel from "@/components/deploy/GitHubAppPanel";
import ProviderIcon from "@/components/deploy/ProviderIcon";
import { Alert, AlertAction, AlertDescription } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupButton,
  InputGroupInput,
} from "@/components/ui/input-group";
import { Label } from "@/components/ui/label";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import { copyText } from "@/composables/feedback";
import TriggerFields from "@/components/deploy/fields/TriggerFields";
import { useAppFormState } from "@/components/deploy/editor";

export default function SourceFields({ wizard = false }: { wizard?: boolean }) {
  const { t } = useTranslation();
  const {
    app,
    isNew,
    f,
    updateF,
    prebuilt,
    setNameTouched,
    check,
    checkSkip,
    checking,
    keyBusy,
    setUrl,
    ensureKey,
    pickRepo,
    setAuth,
    providers,
    setProvider,
    authOptions,
    urlPlaceholder,
    tokenHint,
    originOptions,
    originLocked,
    setOrigin,
    setPrebuilt,
    newHostKey,
    trustHostKey,
    runCheck,
    statusToken,
    err,
    pathsError,
  } = useAppFormState();
  const nameField = (
    <Field data-invalid={!!err("name") || undefined}>
      <FieldLabel htmlFor="app-name">{t("deploy.form.name")}</FieldLabel>
      <Input
        className="font-mono"
        id="app-name"
        value={f.name}
        onChange={(e) => {
          updateF((d) => {
            d.name = e.target.value;
          });
          setNameTouched(true);
        }}
        disabled={!isNew}
        maxLength={40}
        spellCheck="false"
        autoComplete="off"
        placeholder="my-app"
      />
      {err("name") ? (
        <FieldError>{err("name")}</FieldError>
      ) : (
        <FieldDescription>{t("deploy.form.nameHint")}</FieldDescription>
      )}
    </Field>
  );
  return (
    <>
      <SegmentedControl
        value={prebuilt ? "image" : "git"}
        options={originOptions}
        disabled={originLocked}
        onValueChange={setOrigin}
      />
      {prebuilt ? (
        <>
          <Field data-invalid={!!err("spec.build.image") || undefined}>
            <FieldLabel htmlFor="app-image">{t("deploy.form.prebuiltImage")}</FieldLabel>
            <Input
              className="font-mono"
              id="app-image"
              value={f.prebuilt}
              onChange={(e) => setPrebuilt(e.target.value)}
              placeholder="ghcr.io/acme/shop:1.4"
              spellCheck="false"
              autoComplete="off"
            />
            {err("spec.build.image") ? (
              <FieldError>{err("spec.build.image")}</FieldError>
            ) : (
              <FieldDescription>
                {t("deploy.form.prebuiltHint")}
                <RouterLink to="/settings#registries" className="underline underline-offset-2">
                  {t("deploy.form.registriesLink")}
                </RouterLink>
                .
              </FieldDescription>
            )}
          </Field>
          <div className="grid gap-3 sm:grid-cols-2">
            {nameField}
            {wizard && <TriggerFields />}
          </div>
        </>
      ) : (
        <>
          <ChoiceGroup
            value={f.provider}
            onValueChange={setProvider}
            className="grid-cols-2 sm:grid-cols-5"
          >
            {providers.map((p) => (
              <ChoiceTile
                key={p.value}
                value={p.value}
                label={p.label}
                sub={p.sub}
                icon={<ProviderIcon provider={p.value} className="size-4" />}
              />
            ))}
          </ChoiceGroup>
          <Field>
            <FieldLabel>{t("deploy.form.access")}</FieldLabel>
            <SegmentedControl value={f.auth} options={authOptions} onValueChange={setAuth} />
          </Field>
          {f.auth === "github_app" ? (
            <GitHubAppPanel url={f.url} error={err("spec.source.url")} onPick={pickRepo} />
          ) : (
            <Field data-invalid={!!err("spec.source.url") || undefined}>
              <FieldLabel htmlFor="app-url">Git URL</FieldLabel>
              <Input
                className="font-mono"
                id="app-url"
                value={f.url}
                onChange={(e) => setUrl(e.target.value)}
                placeholder={urlPlaceholder}
                spellCheck="false"
                autoComplete="off"
              />
              {err("spec.source.url") && <FieldError>{err("spec.source.url")}</FieldError>}
            </Field>
          )}
          {f.auth === "key" && (
            <Field data-invalid={!!err("key_id") || undefined}>
              <div className="flex items-center justify-between gap-2">
                <FieldLabel htmlFor="app-deploy-key">{t("deploy.form.deployKey")}</FieldLabel>
                {!isNew && f.publicKey && (
                  <Button
                    type="button"
                    variant="ghost"
                    disabled={keyBusy}
                    onClick={() => {
                      void ensureKey(true);
                    }}
                  >
                    <RefreshCw />
                    {t("deploy.form.newKey")}
                  </Button>
                )}
              </div>
              <InputGroup>
                <InputGroupInput
                  id="app-deploy-key"
                  value={f.publicKey || (keyBusy ? "…" : "")}
                  readOnly
                  className="font-mono text-xs"
                />
                <InputGroupAddon align="inline-end">
                  {keyBusy ? (
                    <Spinner swap />
                  ) : (
                    <InputGroupButton
                      size="icon-xs"
                      aria-label={t("common.copy")}
                      disabled={!f.publicKey}
                      onClick={() => {
                        copyText(f.publicKey);
                      }}
                    >
                      <Copy />
                    </InputGroupButton>
                  )}
                </InputGroupAddon>
              </InputGroup>
              {err("key_id") ? (
                <FieldError>{err("key_id")}</FieldError>
              ) : (
                <FieldDescription>{t(`deploy.form.keyHint.${f.provider}`)}</FieldDescription>
              )}
              {f.keyId && !isNew && (
                <span className="text-warning-fg text-xs">{t("deploy.form.newKeyNote")}</span>
              )}
            </Field>
          )}
          {f.auth === "token" && (
            <Field data-invalid={!!err("token") || undefined}>
              <FieldLabel htmlFor="app-token">{t("deploy.form.token")}</FieldLabel>
              <Input
                className="font-mono"
                id="app-token"
                value={f.token}
                onChange={(e) =>
                  updateF((d) => {
                    d.token = e.target.value;
                  })
                }
                type="password"
                autoComplete="off"
                placeholder={app?.has_token ? t("deploy.form.tokenStored") : "ghp_… / glpat-…"}
              />
              {err("token") ? (
                <FieldError>{err("token")}</FieldError>
              ) : (
                <FieldDescription>{tokenHint}</FieldDescription>
              )}
            </Field>
          )}
          {statusToken && (
            <Field>
              <FieldLabel htmlFor="app-status-token">{t("deploy.form.statusToken")}</FieldLabel>
              <Input
                className="font-mono"
                id="app-status-token"
                value={f.token}
                onChange={(e) =>
                  updateF((d) => {
                    d.token = e.target.value;
                  })
                }
                type="password"
                autoComplete="off"
                placeholder={app?.has_token ? t("deploy.form.tokenStored") : ""}
              />
              <FieldDescription>{t("deploy.form.statusTokenHint")}</FieldDescription>
            </Field>
          )}
          <div className="grid gap-3 sm:grid-cols-2">
            {nameField}
            <Field data-invalid={!!err("spec.source.root") || undefined}>
              <FieldLabel htmlFor="app-root">{t("deploy.form.root")}</FieldLabel>
              <Input
                className="font-mono"
                id="app-root"
                value={f.root}
                onChange={(e) =>
                  updateF((d) => {
                    d.root = e.target.value;
                  })
                }
                placeholder="/"
                spellCheck="false"
                autoComplete="off"
              />
              {err("spec.source.root") ? (
                <FieldError>{err("spec.source.root")}</FieldError>
              ) : (
                <FieldDescription>{t("deploy.form.rootHint")}</FieldDescription>
              )}
            </Field>
          </div>
          <Field data-invalid={!!pathsError || undefined}>
            <FieldLabel htmlFor="app-paths">{t("deploy.form.paths")}</FieldLabel>
            <TagsInput
              value={f.paths}
              onValueChange={(v) =>
                updateF((d) => {
                  d.paths = v;
                })
              }
              addOnBlur={true}
              addOnPaste={true}
              delimiter={/[\s,]+/}
              className="font-mono text-xs"
            >
              {f.paths.map((v) => (
                <TagsInputItem key={v} value={v}>
                  <TagsInputItemText />
                  <TagsInputItemDelete />
                </TagsInputItem>
              ))}
              <TagsInputInput id="app-paths" placeholder="packages/shared" spellCheck="false" />
            </TagsInput>
            {pathsError ? (
              <FieldError>{pathsError}</FieldError>
            ) : (
              <FieldDescription>{t("deploy.form.pathsHint")}</FieldDescription>
            )}
          </Field>
          {wizard && <TriggerFields />}
          <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
            <Label className="flex items-center gap-2 text-sm font-normal">
              <Switch
                checked={f.submodules}
                onCheckedChange={(v) =>
                  updateF((d) => {
                    d.submodules = v;
                  })
                }
              />
              {t("deploy.form.submodules")}
            </Label>
            <Label
              title={t("deploy.form.lfsHint")}
              className="flex items-center gap-2 text-sm font-normal"
            >
              <Switch
                checked={f.lfs}
                onCheckedChange={(v) =>
                  updateF((d) => {
                    d.lfs = v;
                  })
                }
              />
              Git LFS
            </Label>
          </div>
          <div className="flex flex-wrap items-center gap-3">
            <Button
              type="button"
              variant="outline"
              disabled={checking || !f.url.trim()}
              onClick={() => {
                void runCheck();
              }}
            >
              {checking && <Spinner />}
              {t("deploy.form.check")}
            </Button>
            {check?.ok && (
              <span className="text-success flex items-start gap-1.5 text-xs">
                <CircleCheck className="mt-px size-3.5 shrink-0" />
                {t("deploy.form.checkOk", {
                  b: check.branches.length,
                  t: check.tags.length,
                })}
                {!check.found && (
                  <>
                    {"· "}
                    {f.trigger === "tag" ? t("deploy.form.noTag") : t("deploy.form.noBranch")}
                  </>
                )}
              </span>
            )}
          </div>
          {check && !check.ok && (
            <Alert variant="destructive">
              <CircleAlert />
              <AlertDescription className="flex flex-col gap-1">
                <span className="break-words">{check.error}</span>
                {checkSkip && <span className="text-xs">{t("deploy.form.checkSkip")}</span>}
              </AlertDescription>
              {newHostKey && (
                <AlertAction>
                  <Button type="button" variant="outline" onClick={trustHostKey}>
                    {t("deploy.form.trustHostKey")}
                  </Button>
                </AlertAction>
              )}
            </Alert>
          )}
          {f.hostKey && (
            <p title={f.hostKey} className="text-muted-foreground truncate font-mono text-xs">
              {t("deploy.form.hostKey")}
              {": "}
              {f.hostKey}
            </p>
          )}
        </>
      )}
    </>
  );
}
