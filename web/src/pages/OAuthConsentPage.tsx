import { useTranslation } from "react-i18next";
import { useRoute } from "@/lib/nav";
import { useState } from "react";
import { cn } from "@/lib/utils";
import { ShieldAlert } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { approveOAuthRequest, denyOAuthRequest, getOAuthRequest } from "@/api/gen";
import AuthShell from "@/components/AuthShell";
import { ErrorAlert } from "@/components/kit/alert";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Skeleton } from "@/components/ui/skeleton";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { describeError } from "@/composables/feedback";
import { withSudo } from "@/composables/sudo";

export default function OAuthConsentPage() {
  const { t } = useTranslation();
  const route = useRoute();
  const id = String(route.query.request ?? "");
  const req = useQuery({
    queryKey: ["oauth-request", id],
    queryFn: async () =>
      (
        await getOAuthRequest({
          path: {
            id,
          },
        })
      ).data,
    retry: false,
    enabled: !!id,
  });
  const [access, setAccess] = useState<"read" | "write">("read");
  const [destructive, setDestructive] = useState(false);
  const [sudo, setSudo] = useState(false);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [done, setDone] = useState(false);
  const host = (() => {
    try {
      return new URL(req.data?.redirect_uri ?? "").host;
    } catch {
      return "";
    }
  })();
  async function decide(allow: boolean) {
    setBusy(allow ? "allow" : "deny");
    setError("");
    try {
      const path = { id };
      const { data } = allow
        ? await withSudo(() =>
            approveOAuthRequest({
              path,
              body: {
                access,
                destructive: access === "write" && destructive,
                sudo: access === "write" && sudo,
              },
            }),
          )
        : await denyOAuthRequest({
            path,
          });
      setDone(true);
      location.assign(data.redirect);
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy("");
    }
  }
  return (
    <AuthShell
      title={
        req.data
          ? t("oauth.title", {
              client: req.data.client_name,
            })
          : t("oauth.title", {
              client: "MCP",
            })
      }
      description={t("oauth.hint")}
    >
      {req.isPending && id ? (
        <Skeleton className="h-40" />
      ) : !id || req.isError ? (
        <ErrorAlert>{t("oauth.expired")}</ErrorAlert>
      ) : done ? (
        <p className="text-muted-foreground flex items-center gap-2 text-sm">
          <Spinner />
          {t("oauth.redirecting")}
        </p>
      ) : (
        <div className="flex flex-col gap-4">
          <div className="flex flex-col gap-2">
            <span className="text-sm font-medium">{t("oauth.access")}</span>
            <RadioGroup
              value={access}
              onValueChange={(v) => setAccess(v as "read" | "write")}
              className="gap-2"
            >
              {(["read", "write"] as const).map((a) => (
                <Label
                  key={a}
                  className={cn(
                    "choice flex cursor-pointer items-start gap-3 rounded-lg border p-3 font-normal",
                    access === a && "choice-on",
                  )}
                >
                  <RadioGroupItem value={a} className="mt-0.5" />
                  <span className="flex flex-col gap-0.5">
                    <span className="text-sm font-medium">{t(`oauth.${a}`)}</span>
                    <span className="text-muted-foreground text-sm">{t(`oauth.${a}Hint`)}</span>
                  </span>
                </Label>
              ))}
            </RadioGroup>
          </div>
          {access === "write" && (
            <label className="flex cursor-pointer items-start justify-between gap-3">
              <span className="flex flex-col gap-0.5">
                <span className="flex items-center gap-1.5 text-sm font-medium">
                  <ShieldAlert className="text-warning-fg size-3.5" />
                  {t("oauth.destructive")}
                </span>
                <span className="text-muted-foreground text-sm">{t("oauth.destructiveHint")}</span>
              </span>
              <Switch checked={destructive} onCheckedChange={setDestructive} className="mt-0.5" />
            </label>
          )}
          {access === "write" && (
            <label className="flex cursor-pointer items-start justify-between gap-3">
              <span className="flex flex-col gap-0.5">
                <span className="flex items-center gap-1.5 text-sm font-medium">
                  <ShieldAlert className="text-warning-fg size-3.5" />
                  {t("oauth.sudo")}
                </span>
                <span className="text-muted-foreground text-sm">{t("oauth.sudoHint")}</span>
              </span>
              <Switch checked={sudo} onCheckedChange={setSudo} className="mt-0.5" />
            </label>
          )}
          <p className="text-muted-foreground text-sm [overflow-wrap:anywhere]">
            {t("oauth.redirect", {
              host,
            })}
          </p>
          {error && <ErrorAlert>{error}</ErrorAlert>}
          <div className="flex gap-2">
            <Button
              variant="outline"
              size="lg"
              disabled={!!busy}
              onClick={() => {
                void decide(false);
              }}
              className="flex-1"
            >
              {busy === "deny" && <Spinner />}
              {t("oauth.deny")}
            </Button>
            <Button
              size="lg"
              disabled={!!busy}
              onClick={() => {
                void decide(true);
              }}
              className="flex-1"
            >
              {busy === "allow" && <Spinner />}
              {t("oauth.allow")}
            </Button>
          </div>
        </div>
      )}
    </AuthShell>
  );
}
