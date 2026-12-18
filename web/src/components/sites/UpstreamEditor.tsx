import { useTranslation } from "react-i18next";
import { useId, useState } from "react";
import { produce, type Draft } from "immer";
import { tx } from "@/i18n";
import { Dynamic } from "@/lib/dynamic";
import { cn } from "@/lib/utils";
import { CircleCheck, CircleDashed, CircleX, Container, Copy, Plus, Radar, X } from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import {
  checkUpstreams,
  listUpstreamContainers,
  type MeshPeer,
  type Upstream,
  type UpstreamCheck,
  type UpstreamContainer,
  type UpstreamContainerPort,
} from "@/api/gen";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/kit/command";
import {
  Field,
  FieldContent,
  FieldDescription,
  FieldError,
  FieldLabel,
} from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { copyText, describeError } from "@/composables/feedback";
import { queries } from "@/queries";
import { Chip } from "@/components/kit/chip";
import { TextButton } from "@/components/kit/text-button";

type Props = {
  siteName: string;
  stream?: boolean;
  fastcgi?: boolean;
  protocol?: "tcp" | "udp";
  errorPrefix?: string;
  errors?: Record<string, string>;
} & { value: Upstream; onValueChange?: (value: Upstream) => void };
export default function UpstreamEditor({
  siteName,
  stream,
  fastcgi,
  protocol,
  errorPrefix,
  errors,
  value: model,
  onValueChange,
}: Props) {
  const { t } = useTranslation();
  const uid = useId();
  const [picker, setPicker] = useState(false);
  const [checking, setChecking] = useState(false);
  const [checkError, setCheckError] = useState("");
  const [checked, setChecked] = useState<{ key: string; items: UpstreamCheck[] } | null>(null);
  const modelKey = JSON.stringify(model);
  const results = checked?.key === modelKey ? checked.items : null;
  function update(fn: (d: Draft<Upstream>) => void) {
    onValueChange?.(produce(model, fn));
  }
  const containers = useQuery({
    queryKey: ["upstream-containers"],
    queryFn: async () => (await listUpstreamContainers()).data.items,
    enabled: picker,
    staleTime: 10_000,
  });
  const peers = useQuery({
    ...queries.meshPeers(),
    staleTime: 30_000,
  });
  const peerList = (peers.data ?? [])
    .filter((p) => p.addresses.some((a) => !a.includes(":")))
    .slice(0, 12);
  function peerAddress(p: MeshPeer) {
    return p.addresses.find((a) => !a.includes(":")) ?? p.addresses[0]!;
  }
  function addPeer(p: MeshPeer) {
    const servers = model.servers ?? [];
    const port =
      servers.map((s) => s.address.match(/:(\d+)$/)?.[1]).find(Boolean) ?? (stream ? "" : "80");
    const address = `${peerAddress(p)}:${port}`;
    if (servers.some((s) => s.address === address)) return;
    const empty = servers.findIndex((s) => !s.address.trim());
    update((d) => {
      if (empty >= 0) d.servers![empty]!.address = address;
      else d.servers = [...servers, { address }];
    });
  }
  const label = `ingrest.${stream ? "stream" : "http"}.upstreams.${siteName || "<site>"}_${model.name || "<upstream>"}.port`;
  const byAddress = new Map((results ?? []).filter((r) => !r.container).map((r) => [r.address, r]));
  const discovered = (results ?? []).filter((r) => r.container || (!r.address && r.hint));
  function err(path: string) {
    return errors?.[`${errorPrefix}${path}`];
  }
  function addServer(address = "") {
    update((d) => {
      d.servers = [
        ...(d.servers ?? []),
        {
          address,
        },
      ];
    });
  }
  function setReuse(on: boolean) {
    update((d) => {
      d.keepalive_off = on ? undefined : true;
      if (!on) d.keepalive = undefined;
    });
  }
  function setHealth(on: boolean) {
    update((d) => {
      d.health = on ? {} : undefined;
    });
  }
  function healthNum(key: "interval" | "timeout" | "fails" | "passes", v: string | number) {
    update((d) => {
      d.health = {
        ...d.health,
        [key]: v === "" ? undefined : Number(v),
      };
    });
  }
  const healthFields = [
    {
      key: "interval",
      max: 300,
      placeholder: "5",
    },
    {
      key: "timeout",
      max: 60,
      placeholder: "2",
    },
    {
      key: "fails",
      max: 10,
      placeholder: "2",
    },
    {
      key: "passes",
      max: 10,
      placeholder: "2",
    },
  ] as const;
  function removeServer(i: number) {
    update((d) => {
      d.servers = (d.servers ?? []).filter((_, j) => j !== i);
    });
  }
  function pick(p: UpstreamContainerPort) {
    setPicker(false);
    if (p.address) {
      const rest = (model.servers ?? []).filter((s) => s.address.trim());
      if (!rest.some((s) => s.address === p.address))
        rest.push({
          address: p.address,
        });
      update((d) => {
        d.servers = rest;
      });
      return;
    }
    update((d) => {
      d.discovery = true;
    });
    void copyText(`${label}=${p.port}`);
  }
  function portUsable(c: UpstreamContainer, p: UpstreamContainerPort) {
    return !!p.address || c.discoverable;
  }
  async function check() {
    setChecking(true);
    setCheckError("");
    try {
      const { data } = await checkUpstreams({
        body: {
          upstreams: [
            {
              ...model,
              servers: (model.servers ?? []).filter((s) => s.address.trim()),
            },
          ],
          site: siteName,
          stream: stream,
          protocol: protocol,
        },
      });
      setChecked({ key: modelKey, items: data.items });
    } catch (e) {
      setCheckError(describeError(e));
    } finally {
      setChecking(false);
    }
  }
  function icon(r?: UpstreamCheck) {
    if (!r) return CircleDashed;
    return r.status === "ok" ? CircleCheck : r.status === "failed" ? CircleX : CircleDashed;
  }
  function tone(r?: UpstreamCheck) {
    if (!r) return "text-muted-foreground/70";
    return r.status === "ok"
      ? "text-success"
      : r.status === "failed"
        ? "text-destructive"
        : "text-muted-foreground";
  }
  function detail(r: UpstreamCheck) {
    if (r.status === "ok")
      return [r.resolved?.join(", "), r.latency_ms !== undefined ? `${r.latency_ms} ms` : ""]
        .filter(Boolean)
        .join(" · ");
    return r.error ?? "";
  }
  return (
    <div className="flex flex-col gap-4">
      <Field data-invalid={!!err("servers") || undefined}>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <FieldLabel>{t("sites.upstreamServers")}</FieldLabel>
          <div className="flex gap-2">
            <Popover open={picker} onOpenChange={setPicker}>
              <PopoverTrigger render={<Button variant="outline" />}>
                <Container />
                {t("sites.fromContainer")}
              </PopoverTrigger>
              <PopoverContent align="end" className="w-[360px] max-w-[calc(100vw-2rem)] p-0">
                <Command>
                  <CommandInput placeholder={t("sites.searchContainers")} />
                  <CommandList>
                    {containers.isPending ? (
                      <div className="flex justify-center p-4">
                        <Spinner />
                      </div>
                    ) : (
                      containers.isError && (
                        <p className="text-destructive p-3 text-sm">
                          {describeError(containers.error)}
                        </p>
                      )
                    )}
                    <CommandEmpty>{t("sites.noContainers")}</CommandEmpty>
                    {(containers.data ?? []).map((c) => (
                      <CommandGroup key={c.id} heading={`${c.name} · ${c.runtime}`}>
                        {c.ports.map((p) => (
                          <CommandItem
                            key={`${c.id}-${p.port}-${p.protocol}`}
                            value={`${c.name} ${c.image} ${p.port}`}
                            disabled={!portUsable(c, p)}
                            onSelect={() => {
                              pick(p);
                            }}
                          >
                            <span className="font-mono text-xs">
                              {p.port}/{p.protocol}
                            </span>
                            <span className="text-muted-foreground ml-auto truncate font-mono text-xs">
                              {p.address ??
                                (c.discoverable ? t("sites.viaLabel") : t("sites.otherRuntime"))}
                            </span>
                          </CommandItem>
                        ))}
                        {!c.ports.length && (
                          <CommandItem value={`${c.name} none`} disabled>
                            <span className="text-muted-foreground text-xs">
                              {t("sites.noPorts")}
                            </span>
                          </CommandItem>
                        )}
                      </CommandGroup>
                    ))}
                  </CommandList>
                </Command>
              </PopoverContent>
            </Popover>
            <Button variant="outline" disabled={checking} onClick={check}>
              {checking ? <Spinner swap /> : <Radar />}
              {t("sites.checkTcp")}
            </Button>
          </div>
        </div>
        <div className="flex flex-col gap-2">
          {(model.servers ?? []).map((s, i) => (
            <div key={i} className="flex flex-col gap-1">
              <div className="flex items-center gap-2">
                <Dynamic
                  is={icon(byAddress.get(s.address))}
                  className={cn(["size-4 shrink-0", tone(byAddress.get(s.address))])}
                />
                <Input
                  value={s.address}
                  onChange={(e) =>
                    update((d) => {
                      d.servers![i]!.address = e.target.value;
                    })
                  }
                  placeholder="127.0.0.1:8080"
                  spellCheck="false"
                  aria-label={t("sites.routes.address")}
                  aria-invalid={!!err(`servers[${i}].address`) || undefined}
                  className="min-w-0 flex-1 font-mono"
                />
                <Input
                  value={s.weight ?? ""}
                  type="number"
                  min={0}
                  max={100}
                  title={t("sites.weight")}
                  placeholder={t("sites.weightShort")}
                  onChange={(e) =>
                    update((d) => {
                      d.servers![i]!.weight =
                        e.target.value === "" ? undefined : Number(e.target.value);
                    })
                  }
                  className="w-16 shrink-0"
                />
                <label className="text-muted-foreground flex shrink-0 items-center gap-1.5 text-xs">
                  <Checkbox
                    checked={s.backup}
                    onCheckedChange={(v) =>
                      update((d) => {
                        d.servers![i]!.backup = v === true;
                      })
                    }
                  />
                  {t("sites.backup")}
                </label>
                <Button
                  variant="ghost"
                  size="icon"
                  title={t("common.delete")}
                  onClick={() => {
                    removeServer(i);
                  }}
                  className="shrink-0"
                >
                  <X />
                </Button>
              </div>
              {err(`servers[${i}].address`) || err(`servers[${i}].weight`) ? (
                <p className="text-destructive pl-6 text-sm">
                  {err(`servers[${i}].address`) || err(`servers[${i}].weight`)}
                </p>
              ) : (
                byAddress.get(s.address) && (
                  <p className="text-muted-foreground pl-6 text-sm">
                    {detail(byAddress.get(s.address)!)}
                    {byAddress.get(s.address)!.hint_text && (
                      <span className="text-warning-fg block">
                        {byAddress.get(s.address)!.hint_text}
                      </span>
                    )}
                  </p>
                )
              )}
            </div>
          ))}
          <Button
            variant="outline"
            onClick={() => {
              addServer();
            }}
            className="self-start"
          >
            <Plus />
            {t("sites.addServer")}
          </Button>
        </div>
        {peerList.length > 0 && (
          <div className="flex flex-col gap-1.5">
            <span className="text-muted-foreground text-xs">{t("sites.meshPeers")}</span>
            <div className="flex flex-wrap gap-1.5">
              {peerList.map((p) => (
                <Chip
                  key={`${p.kind}-${p.name}`}
                  title={p.dns_name}
                  onClick={() => {
                    addPeer(p);
                  }}
                >
                  <span
                    className={cn([
                      "size-1.5 rounded-full",
                      p.online ? "bg-success" : "bg-muted-foreground/40",
                    ])}
                  />
                  {p.name}
                  <span className="text-muted-foreground font-mono">{peerAddress(p)}</span>
                </Chip>
              ))}
            </div>
          </div>
        )}
        <FieldDescription>{t("sites.serversHint")}</FieldDescription>
        {err("servers") && <FieldError>{err("servers")}</FieldError>}
      </Field>
      {discovered.length > 0 && (
        <div className="bg-muted/50 flex flex-col gap-1.5 rounded-lg p-3 text-xs">
          {discovered.map((r, i) => (
            <div key={i} className="flex items-start gap-2">
              <Dynamic is={icon(r)} className={cn(["mt-px size-3.5 shrink-0", tone(r)])} />
              <span className="min-w-0">
                <span className="font-mono">{r.container ?? model.name}</span>
                {r.address && (
                  <span className="text-muted-foreground font-mono">
                    {" · "}
                    {r.address}
                  </span>
                )}
                {detail(r) && (
                  <span className="text-muted-foreground">
                    {" · "}
                    {detail(r)}
                  </span>
                )}
                {r.hint_text && <span className="text-warning-fg block">{r.hint_text}</span>}
              </span>
            </div>
          ))}
        </div>
      )}
      {checkError && <p className="text-destructive text-sm">{checkError}</p>}
      <Field orientation="horizontal" className="items-start border-t pt-4">
        <div className="flex min-w-0 flex-1 flex-col gap-1">
          <FieldLabel htmlFor={`${uid}-discovery`}>{t("sites.discovery")}</FieldLabel>
          <TextButton
            muted
            onClick={() => {
              void copyText(`${label}=<port>`);
            }}
            className="self-start font-mono text-xs break-all"
          >
            {label}
            {"=<port>"}
            <Copy className="size-3" />
          </TextButton>
        </div>
        <Switch
          id={`${uid}-discovery`}
          checked={model.discovery}
          onCheckedChange={(v) =>
            update((d) => {
              d.discovery = v;
            })
          }
        />
      </Field>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field data-invalid={!!err("balance") || undefined}>
          <FieldLabel>{t("sites.balance")}</FieldLabel>
          <Select
            value={model.balance ?? "round_robin"}
            onValueChange={(v) => {
              update((d) => {
                d.balance = v === "round_robin" ? undefined : (v as Upstream["balance"]);
              });
            }}
          >
            <SelectTrigger className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {(stream
                ? ["round_robin", "least_conn", "ewma"]
                : ["round_robin", "least_conn", "ip_hash", "ewma"]
              ).map((b) => (
                <SelectItem key={b} value={b}>
                  {tx(`sites.balances.${b}`)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          {model.balance === "ewma" && <FieldDescription>{t("sites.ewmaHint")}</FieldDescription>}
          {err("balance") && <FieldError>{err("balance")}</FieldError>}
        </Field>
        {!stream && (fastcgi || !model.keepalive_off) && (
          <Field data-invalid={!!err("keepalive") || undefined}>
            <FieldLabel htmlFor={`${uid}-keepalive`}>{t("sites.keepalive")}</FieldLabel>
            <Input
              id={`${uid}-keepalive`}
              value={model.keepalive ?? ""}
              type="number"
              min={1}
              max={1024}
              placeholder={fastcgi ? undefined : "32"}
              onChange={(e) =>
                update((d) => {
                  d.keepalive = e.target.value === "" ? undefined : Number(e.target.value);
                  if (fastcgi && d.keepalive !== undefined) d.keepalive_off = undefined;
                })
              }
            />
            {fastcgi && <FieldDescription>{t("sites.keepaliveFastcgiHint")}</FieldDescription>}
            {err("keepalive") && <FieldError>{err("keepalive")}</FieldError>}
          </Field>
        )}
      </div>
      {!stream && !fastcgi && (
        <Field orientation="horizontal">
          <FieldContent>
            <FieldLabel htmlFor={`${uid}-reuse`}>{t("sites.keepaliveOn")}</FieldLabel>
            <FieldDescription>{t("sites.keepaliveHint")}</FieldDescription>
          </FieldContent>
          <Switch id={`${uid}-reuse`} checked={!model.keepalive_off} onCheckedChange={setReuse} />
        </Field>
      )}
      {!stream && (
        <Field orientation="horizontal">
          <FieldContent>
            <FieldLabel htmlFor={`${uid}-sticky`}>{t("sites.sticky")}</FieldLabel>
            <FieldDescription>{t("sites.stickyHint")}</FieldDescription>
          </FieldContent>
          <Switch
            id={`${uid}-sticky`}
            checked={model.sticky}
            onCheckedChange={(v) =>
              update((d) => {
                d.sticky = v;
              })
            }
          />
        </Field>
      )}
      {err("sticky") && <p className="text-destructive -mt-2 text-sm">{err("sticky")}</p>}
      {(protocol !== "udp" || model.health) && (
        <div className="flex flex-col gap-4 border-t pt-4">
          <Field orientation="horizontal">
            <FieldContent>
              <FieldLabel htmlFor={`${uid}-health`}>{t("sites.health")}</FieldLabel>
              <FieldDescription>
                {stream ? t("sites.healthTcp") : t("sites.healthHint")}
              </FieldDescription>
            </FieldContent>
            <Switch id={`${uid}-health`} checked={!!model.health} onCheckedChange={setHealth} />
          </Field>
          {err("health") && <p className="text-destructive -mt-2 text-sm">{err("health")}</p>}
          {model.health && (
            <>
              {!stream && (
                <div className="grid gap-4 sm:grid-cols-2">
                  <Field data-invalid={!!err("health.path") || undefined}>
                    <FieldLabel htmlFor={`${uid}-health-path`}>{t("sites.healthPath")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id={`${uid}-health-path`}
                      value={model.health.path ?? ""}
                      onChange={(e) =>
                        update((d) => {
                          d.health!.path = e.target.value;
                        })
                      }
                      placeholder="/"
                      spellCheck="false"
                    />
                    <FieldDescription>{t("sites.healthPathHint")}</FieldDescription>
                    {err("health.path") && <FieldError>{err("health.path")}</FieldError>}
                  </Field>
                  <Field data-invalid={!!err("health.host") || undefined}>
                    <FieldLabel htmlFor={`${uid}-health-host`}>{t("sites.healthHost")}</FieldLabel>
                    <Input
                      className="font-mono"
                      id={`${uid}-health-host`}
                      value={model.health.host ?? ""}
                      onChange={(e) =>
                        update((d) => {
                          d.health!.host = e.target.value;
                        })
                      }
                      spellCheck="false"
                    />
                    {err("health.host") && <FieldError>{err("health.host")}</FieldError>}
                  </Field>
                </div>
              )}
              <div className="grid grid-cols-2 gap-4 sm:grid-cols-4">
                {healthFields.map((f) => (
                  <Field key={f.key} data-invalid={!!err(`health.${f.key}`) || undefined}>
                    <FieldLabel htmlFor={`up-health-${f.key}`}>
                      {tx(`sites.health${f.key[0]!.toUpperCase()}${f.key.slice(1)}`)}
                    </FieldLabel>
                    <Input
                      id={`up-health-${f.key}`}
                      value={model.health?.[f.key] ?? ""}
                      type="number"
                      min={1}
                      max={f.max}
                      placeholder={f.placeholder}
                      onChange={(e) => healthNum(f.key, e.target.value)}
                    />
                    {err(`health.${f.key}`) && <FieldError>{err(`health.${f.key}`)}</FieldError>}
                  </Field>
                ))}
              </div>
            </>
          )}
        </div>
      )}
    </div>
  );
}
