import { useTranslation } from "react-i18next";
import { PickerButton } from "@/components/kit/picker-button";
import { useState } from "react";
import { cn } from "@/lib/utils";
import {
  Check,
  ChevronsUpDown,
  ExternalLink,
  Lock,
  RefreshCw,
  Trash2,
  TriangleAlert,
} from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import ConfirmDialog from "@/components/ConfirmDialog";
import CronTaskLink from "@/components/cron/CronTaskLink";
import {
  createGitHubAppManifest,
  deleteGitHubApp,
  getGitHubApp,
  listApps,
  listGitHubRepos,
  type GitHubRepo,
} from "@/api/gen";
import ProviderIcon from "@/components/deploy/ProviderIcon";
import { Alert, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/kit/command";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { describeError, notifyError, notifySuccess } from "@/composables/feedback";
import PublicUnreachable from "@/components/settings/PublicUnreachable";
import { useHookBase } from "@/composables/publicOrigin";
import { withSudo } from "@/composables/sudo";

type Props = {
  url: string;
  error?: string;
} & { onPick?: (repo: GitHubRepo) => void };
export default function GitHubAppPanel({ url, error, onPick }: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const [org, setOrg] = useState("");
  const [forOrg, setForOrg] = useState(false);
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  const origin = location.origin;
  const hooks = useHookBase();
  const app = useQuery({
    queryKey: ["github-app"],
    queryFn: async () => (await getGitHubApp()).data,
  });
  const repos = useQuery({
    queryKey: ["github-app", "repos"],
    queryFn: async () => (await listGitHubRepos()).data.items,
    enabled: !!app.data?.configured,
    retry: false,
  });
  const selected =
    /^https:\/\/github\.com\/([^/]+\/[^/]+?)(?:\.git)?\/?$/.exec(url.trim())?.[1] ?? "";
  function pick(repo: GitHubRepo) {
    setOpen(false);
    onPick?.(repo);
  }
  async function create() {
    setBusy(true);
    try {
      const { data } = await withSudo(() =>
        createGitHubAppManifest({
          body: {
            origin,
            org: (forOrg && org.trim()) || undefined,
            webhook_base: hooks ?? undefined,
          },
        }),
      );
      const form = document.createElement("form");
      form.method = "post";
      form.action = data.url;
      const input = document.createElement("input");
      input.type = "hidden";
      input.name = "manifest";
      input.value = JSON.stringify(data.manifest);
      form.appendChild(input);
      document.body.appendChild(form);
      form.submit();
    } catch (err) {
      notifyError(err);
      setBusy(false);
    }
  }
  const [removeOpen, setRemoveOpen] = useState(false);
  const [affected, setAffected] = useState<string[]>([]);
  async function askRemove() {
    setBusy(true);
    try {
      const { data } = await listApps();
      setAffected(
        data.items
          .filter((a) => a.spec.source.auth === "github_app" && !a.parent_id)
          .map((a) => a.name),
      );
      setRemoveOpen(true);
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  async function remove() {
    setBusy(true);
    try {
      await withSudo(() => deleteGitHubApp());
      notifySuccess(t("deploy.github.removed"));
      setRemoveOpen(false);
      await qc.invalidateQueries({
        queryKey: ["github-app"],
      });
    } catch (err) {
      notifyError(err);
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <div className="bg-muted/50 flex flex-col gap-3 rounded-lg border p-3">
        {app.isPending ? (
          <Spinner />
        ) : app.data?.configured ? (
          <>
            <div className="flex items-start justify-between gap-2">
              <div className="flex min-w-0 flex-col gap-0.5">
                <span className="flex items-center gap-1.5 text-sm font-medium">
                  <ProviderIcon provider="github" className="size-3.5" />
                  {app.data.name}
                </span>
                <span className="text-muted-foreground flex flex-wrap items-center gap-1.5 text-xs">
                  {t("deploy.github.owner", {
                    owner: app.data.owner ?? "",
                  })}
                  <Badge variant="outline">
                    {app.data.webhook
                      ? t("deploy.github.modeWebhook")
                      : t("deploy.github.modePoll")}
                  </Badge>
                  <CronTaskLink task="apps.github_poll" />
                </span>
              </div>
              <div className="flex shrink-0 gap-1">
                <Button
                  variant="outline"
                  render={
                    <a href={app.data.install_url} target="_blank" rel="noopener noreferrer" />
                  }
                  nativeButton={false}
                >
                  <ExternalLink />
                  {t("deploy.github.install")}
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  aria-label={t("common.refresh")}
                  disabled={repos.isFetching}
                  onClick={() => {
                    repos.refetch();
                  }}
                >
                  <RefreshCw className={cn(repos.isFetching && "animate-spin")} />
                </Button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  aria-label={t("common.delete")}
                  disabled={busy}
                  onClick={askRemove}
                >
                  <Trash2 />
                </Button>
              </div>
            </div>
            {app.data.self_signed && app.data.webhook && (
              <Alert variant="warning">
                <TriangleAlert />
                <AlertTitle>{t("deploy.hook.selfSigned")}</AlertTitle>
                <AlertDescription>{t("deploy.github.selfSignedHint")}</AlertDescription>
              </Alert>
            )}
            <Field data-invalid={!!error || undefined}>
              <FieldLabel>{t("deploy.github.repo")}</FieldLabel>
              <Popover open={open} onOpenChange={setOpen}>
                <PopoverTrigger
                  render={
                    <PickerButton mono role="combobox" aria-expanded={open} className="w-full" />
                  }
                >
                  <span
                    className={cn(["truncate", !selected && "text-muted-foreground font-sans"])}
                  >
                    {selected || (repos.isPending ? "…" : t("deploy.github.pickRepo"))}
                  </span>
                  <ChevronsUpDown className="opacity-50" />
                </PopoverTrigger>
                <PopoverContent align="start" className="w-(--anchor-width) min-w-[280px] p-0">
                  <Command>
                    <CommandInput placeholder={t("deploy.github.searchRepo")} />
                    <CommandList>
                      {repos.isPending && (
                        <div className="flex justify-center p-4">
                          <Spinner />
                        </div>
                      )}
                      <CommandEmpty>{t("deploy.github.notFound")}</CommandEmpty>
                      <CommandGroup>
                        {(repos.data ?? []).map((r) => (
                          <CommandItem
                            key={r.full_name}
                            value={r.full_name}
                            onSelect={() => {
                              pick(r);
                            }}
                            className="font-mono text-xs"
                          >
                            <Check
                              className={cn([
                                "size-3.5",
                                r.full_name.toLowerCase() === selected.toLowerCase()
                                  ? "opacity-100"
                                  : "opacity-0",
                              ])}
                            />
                            <span className="truncate">{r.full_name}</span>
                            {r.private && <Lock className="text-muted-foreground ml-auto size-3" />}
                          </CommandItem>
                        ))}
                      </CommandGroup>
                    </CommandList>
                  </Command>
                </PopoverContent>
              </Popover>
              {error ? (
                <FieldError>{error}</FieldError>
              ) : repos.isError ? (
                <FieldDescription className="text-destructive-fg">
                  {describeError(repos.error)}
                </FieldDescription>
              ) : repos.isSuccess && !repos.data?.length ? (
                <FieldDescription>{t("deploy.github.noRepos")}</FieldDescription>
              ) : (
                <FieldDescription>{t("deploy.github.repoHint")}</FieldDescription>
              )}
            </Field>
          </>
        ) : (
          <>
            <div className="flex flex-col gap-0.5">
              <span className="flex items-center gap-1.5 text-sm font-medium">
                <ProviderIcon provider="github" className="size-3.5" />
                {t("deploy.github.title")}
              </span>
              <span className="text-muted-foreground text-sm">{t("deploy.github.hint")}</span>
            </div>
            {hooks === null && <PublicUnreachable />}
            <div className="flex flex-wrap items-center gap-3">
              <Button
                type="button"
                disabled={busy || hooks === null || (forOrg && !org.trim())}
                onClick={create}
              >
                {busy ? <Spinner swap /> : <ProviderIcon provider="github" className="size-4" />}
                {t("deploy.github.create")}
              </Button>
              <Label className="flex items-center gap-2 text-sm font-normal">
                <Switch checked={forOrg} onCheckedChange={setForOrg} />
                {t("deploy.github.forOrg")}
              </Label>
              {forOrg && (
                <Input
                  value={org}
                  onChange={(e) => setOrg(e.target.value)}
                  placeholder={t("deploy.github.orgPlaceholder")}
                  aria-label={t("deploy.github.org")}
                  autoComplete="off"
                  className="w-48 font-mono"
                />
              )}
            </div>
          </>
        )}
      </div>
      <ConfirmDialog
        open={removeOpen}
        onOpenChange={setRemoveOpen}
        title={t("deploy.github.removeTitle")}
        message={
          affected.length
            ? t("deploy.github.removeApps", {
                apps: affected.join(", "),
              })
            : t("deploy.github.removeNoApps")
        }
        action={t("common.delete")}
        busy={busy}
        onConfirm={remove}
      />
    </>
  );
}
