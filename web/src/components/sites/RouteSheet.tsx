import { useState } from "react";
import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import { ChevronRight } from "lucide-react";
import type { Location, Upstream } from "@/api/gen";
import { cn } from "@/lib/utils";
import FormActions from "@/components/FormActions";
import SearchSelect from "@/components/SearchSelect";
import SegmentedControl from "@/components/SegmentedControl";
import ProxyTuningFields from "@/components/sites/ProxyTuningFields";
import RouteCache from "@/components/sites/RouteCache";
import UpstreamEditor from "@/components/sites/UpstreamEditor";
import { useSiteEditor } from "@/components/sites/editor";
import { NEW_UPSTREAM, NO_UPSTREAM } from "@/components/sites/routes";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Switch } from "@/components/ui/switch";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";

type Props = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  index: number | null;
  root?: boolean;
  initial: Location;
  onSave: (route: Location, address: string, upstream?: Upstream) => void;
};

export default function RouteSheet({ open, onOpenChange, index, root, initial, onSave }: Props) {
  const { t } = useTranslation();
  const { site, draft, errors } = useSiteEditor();
  const spec = draft.spec;
  const [route, setRoute] = useImmer<Location>(initial);
  const [address, setAddress] = useState("");
  const pick = (name: string | undefined) => spec.upstreams?.find((u) => u.name === name);
  const [up, setUp] = useImmer<Upstream | undefined>(pick(initial.upstream));
  const [servers, setServers] = useState(false);
  const tuned = !!(
    initial.max_body_size ||
    initial.cache ||
    initial.no_cache ||
    initial.connect_timeout ||
    initial.read_timeout ||
    initial.send_timeout ||
    initial.buffer_size ||
    initial.no_buffering ||
    initial.no_request_buffering ||
    initial.retry
  );
  const [more, setMore] = useState(tuned);
  const proxy = route.action === "proxy";
  const p = root ? "spec.proxy" : index === null ? "" : `spec.locations[${index}]`;
  const err = (k: string) => (p ? errors[`${p}.${k}`] : undefined);
  const fresh = route.upstream === NEW_UPSTREAM;
  const none = !route.upstream || route.upstream === NO_UPSTREAM;
  const shared =
    (!root && spec.proxy?.upstream === route.upstream ? 1 : 0) +
    (spec.locations ?? []).filter((l, j) => (root || j !== index) && l.upstream === route.upstream)
      .length;
  const prefix = (route.match ?? "prefix") === "prefix";
  const id = (k: string) => `route-${k}`;
  return (
    <Sheet open={open} onOpenChange={onOpenChange}>
      <SheetContent size="md" initialFocus>
        <SheetHeader>
          <SheetTitle>
            {root
              ? t("sites.routes.root.title")
              : index === null
                ? t(`sites.routes.new.${route.action}`)
                : t(`sites.routes.edit.${route.action}`)}
          </SheetTitle>
          <SheetDescription>
            {root ? t("sites.routes.root.hint") : t(`sites.routes.hints.${route.action}`)}
          </SheetDescription>
        </SheetHeader>
        <SheetBody>
          <form
            id="route-form"
            className="contents"
            onSubmit={(e) => {
              e.preventDefault();
              onSave(route, address.trim(), up);
            }}
          >
            <SheetSection>
              {!root && (
                <div className="grid gap-4 sm:grid-cols-[auto_1fr]">
                  <Field data-invalid={!!err("match") || undefined}>
                    <FieldLabel>{t("sites.match")}</FieldLabel>
                    <SegmentedControl
                      value={route.match ?? "prefix"}
                      options={(["prefix", "exact", "regex"] as const).map((m) => ({
                        value: m,
                        label: t(`sites.matches.${m}`),
                      }))}
                      onValueChange={(v) => {
                        setRoute((d) => {
                          d.match = v === "prefix" ? undefined : v;
                          if (v !== "prefix") d.strip_prefix = undefined;
                        });
                      }}
                    />
                    {err("match") && <FieldError>{err("match")}</FieldError>}
                  </Field>
                  <Field data-invalid={!!err("path") || undefined}>
                    <FieldLabel htmlFor={id("path")}>{t("sites.path")}</FieldLabel>
                    <Input
                      id={id("path")}
                      className="font-mono"
                      value={route.path}
                      required
                      spellCheck="false"
                      onChange={(e) => {
                        setRoute((d) => {
                          d.path = e.target.value;
                        });
                      }}
                    />
                    {err("path") && <FieldError>{err("path")}</FieldError>}
                  </Field>
                </div>
              )}
              <div className="grid gap-4 sm:grid-cols-2">
                <Field data-invalid={!!err("upstream") || undefined}>
                  <FieldLabel htmlFor={id("target")}>{t("sites.routes.target")}</FieldLabel>
                  <SearchSelect
                    id={id("target")}
                    value={route.upstream || NO_UPSTREAM}
                    mono
                    options={[
                      ...(spec.upstreams ?? []).map((u) => ({ value: u.name, label: u.name })),
                      { value: NEW_UPSTREAM, label: t("sites.routes.newAddress") },
                      ...(root ? [{ value: NO_UPSTREAM, label: t("sites.routes.root.none") }] : []),
                    ]}
                    onValueChange={(v) => {
                      setRoute((d) => {
                        d.upstream = v === NO_UPSTREAM ? undefined : v;
                        if (v === NO_UPSTREAM) {
                          d.https = undefined;
                          d.host = undefined;
                        }
                      });
                      setUp(pick(v));
                    }}
                  />
                  {root && none && (
                    <FieldDescription>{t("sites.noMainUpstreamHint")}</FieldDescription>
                  )}
                  {err("upstream") && <FieldError>{err("upstream")}</FieldError>}
                </Field>
                {fresh && (
                  <Field>
                    <FieldLabel htmlFor={id("address")}>{t("sites.routes.address")}</FieldLabel>
                    <Input
                      id={id("address")}
                      className="font-mono"
                      value={address}
                      required
                      placeholder={route.action === "fastcgi" ? "127.0.0.1:9000" : "127.0.0.1:8080"}
                      spellCheck="false"
                      onChange={(e) => {
                        setAddress(e.target.value);
                      }}
                    />
                    <FieldDescription>{t("sites.routes.addressHint")}</FieldDescription>
                  </Field>
                )}
              </div>
              {up && !fresh && (
                <Collapsible open={servers} onOpenChange={setServers}>
                  <CollapsibleTrigger
                    render={<Button type="button" variant="ghost" className="-ml-2 max-w-full" />}
                  >
                    <ChevronRight
                      className={cn(["transition-transform", servers && "rotate-90"])}
                    />
                    <span className="truncate">
                      {t("sites.routes.servers")}
                      <span className="text-muted-foreground ml-2 font-mono font-normal">
                        {up.discovery
                          ? t("sites.routes.discovery")
                          : (up.servers ?? [])
                              .map((x) => x.address)
                              .filter(Boolean)
                              .join(", ")}
                      </span>
                    </span>
                  </CollapsibleTrigger>
                  <CollapsibleContent className="flex flex-col gap-3 pt-3">
                    {shared > 0 && (
                      <FieldDescription>
                        {t("sites.routes.serversShared", { count: shared })}
                      </FieldDescription>
                    )}
                    <UpstreamEditor
                      value={up}
                      fastcgi={route.action === "fastcgi"}
                      onValueChange={(v) => {
                        setUp(v);
                      }}
                      siteName={site.name}
                      errorPrefix={`spec.upstreams[${(spec.upstreams ?? []).findIndex((u) => u.name === up.name)}].`}
                      errors={errors}
                    />
                  </CollapsibleContent>
                </Collapsible>
              )}
              {none ? null : proxy ? (
                <>
                  <Field orientation="horizontal">
                    <FieldContent>
                      <FieldLabel htmlFor={id("https")}>{t("sites.routes.https")}</FieldLabel>
                      <FieldDescription>{t("sites.routes.httpsHint")}</FieldDescription>
                    </FieldContent>
                    <Switch
                      id={id("https")}
                      checked={!!route.https}
                      onCheckedChange={(v) => {
                        setRoute((d) => {
                          d.https = v || undefined;
                        });
                      }}
                    />
                  </Field>
                  <Field data-invalid={!!err("host") || undefined}>
                    <FieldLabel htmlFor={id("host")}>{t("sites.routes.host")}</FieldLabel>
                    <Input
                      id={id("host")}
                      className="font-mono"
                      value={route.host ?? ""}
                      placeholder={t("sites.routes.hostPlaceholder")}
                      spellCheck="false"
                      onChange={(e) => {
                        setRoute((d) => {
                          d.host = e.target.value || undefined;
                        });
                      }}
                    />
                    <FieldDescription>{t("sites.routes.hostHint")}</FieldDescription>
                    {err("host") && <FieldError>{err("host")}</FieldError>}
                  </Field>
                  {prefix && !root && (
                    <Field
                      orientation="horizontal"
                      data-invalid={!!err("strip_prefix") || undefined}
                    >
                      <FieldContent>
                        <FieldLabel htmlFor={id("strip")}>{t("sites.routes.strip")}</FieldLabel>
                        <FieldDescription>
                          {t("sites.routes.stripHint", {
                            path: route.path || "/api/",
                          })}
                        </FieldDescription>
                        {err("strip_prefix") && <FieldError>{err("strip_prefix")}</FieldError>}
                      </FieldContent>
                      <Switch
                        id={id("strip")}
                        checked={!!route.strip_prefix}
                        onCheckedChange={(v) => {
                          setRoute((d) => {
                            d.strip_prefix = v || undefined;
                          });
                        }}
                      />
                    </Field>
                  )}
                </>
              ) : (
                <Field data-invalid={!!err("script_root") || undefined}>
                  <FieldLabel htmlFor={id("script")}>{t("sites.fastcgi.scriptRoot")}</FieldLabel>
                  <Input
                    id={id("script")}
                    className="font-mono"
                    value={route.script_root ?? ""}
                    placeholder="/var/www/html/public"
                    spellCheck="false"
                    onChange={(e) => {
                      setRoute((d) => {
                        d.script_root = e.target.value || undefined;
                      });
                    }}
                  />
                  <FieldDescription>{t("sites.fastcgi.scriptRootHint")}</FieldDescription>
                  {err("script_root") && <FieldError>{err("script_root")}</FieldError>}
                </Field>
              )}
              {!none && (
                <Collapsible open={more} onOpenChange={setMore}>
                  <CollapsibleTrigger
                    render={<Button type="button" variant="ghost" className="-ml-2" />}
                  >
                    <ChevronRight className={cn(["transition-transform", more && "rotate-90"])} />
                    {t("sites.routes.more")}
                  </CollapsibleTrigger>
                  <CollapsibleContent className="flex flex-col gap-4 pt-3">
                    {!root && (
                      <Field
                        data-invalid={!!err("max_body_size") || undefined}
                        className="sm:max-w-40"
                      >
                        <FieldLabel htmlFor={id("body")}>{t("sites.maxBody")}</FieldLabel>
                        <Input
                          id={id("body")}
                          className="font-mono"
                          value={route.max_body_size ?? ""}
                          placeholder={spec.max_body_size || "1m"}
                          onChange={(e) => {
                            setRoute((d) => {
                              d.max_body_size = e.target.value || undefined;
                            });
                          }}
                        />
                        {err("max_body_size") && <FieldError>{err("max_body_size")}</FieldError>}
                      </Field>
                    )}
                    <ProxyTuningFields
                      value={route}
                      onValueChange={setRoute}
                      kind={route.action === "fastcgi" ? "fastcgi" : "proxy"}
                      errorPrefix={p || "route"}
                      errors={errors}
                    />
                    {proxy && !root && (
                      <RouteCache
                        value={route}
                        onValueChange={setRoute}
                        prefix={p || "route"}
                        errors={errors}
                      />
                    )}
                  </CollapsibleContent>
                </Collapsible>
              )}
            </SheetSection>
          </form>
        </SheetBody>
        <SheetFooter>
          <FormActions
            form="route-form"
            onCancel={() => {
              onOpenChange(false);
            }}
          >
            {index === null && !root ? t("sites.routes.add") : t("sites.routes.done")}
          </FormActions>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  );
}
