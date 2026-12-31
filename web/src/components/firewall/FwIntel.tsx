import { useTranslation } from "react-i18next";
import { useState } from "react";
import { useImmer } from "use-immer";
import SourceTags from "@/components/SourceTags";
import { ArrowRightLeft, Info, Plus, RefreshCw, Trash2, X } from "lucide-react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import CronTaskLink from "@/components/cron/CronTaskLink";
import FormSection from "@/components/FormSection";
import SettingRow from "@/components/SettingRow";
import {
  listFirewallLists,
  updateFirewallLists,
  type FirewallTrustedBots,
  type IpList,
  type ListStatus,
} from "@/api/gen";
import { compact, countryName } from "@/components/shield/shield";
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
import {
  ActionsTrigger,
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
} from "@/components/kit/dropdown-menu";
import { Field, FieldDescription, FieldError, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { Spinner } from "@/components/kit/spinner";
import { Switch } from "@/components/ui/switch";
import { formatRelative, formatTime } from "@/composables/datetime";
import { Alert, AlertDescription } from "@/components/kit/alert";
import { notifyError, notifySuccess } from "@/composables/feedback";
import { COUNTRY_CODES } from "@/lib/countries";
import { tx } from "@/i18n";
import {
  asnNumber,
  asnTag,
  listRefs,
  ruleSourceLists,
  sourceGroups,
  sourceSuggestions,
  tagLabel,
  type ListRef,
  type ListRefs,
} from "./fw";
import { Chip } from "@/components/kit/chip";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";

const TRUSTED_BOTS_URL =
  "https://github.com/ingrest-dev/trusted-bots/releases/download/bots/trusted-bots.txt";

const PRESETS = [
  {
    key: "spamhaus",
    name: "Spamhaus DROP",
    url: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/spamhaus_drop.netset",
  },
  {
    key: "spamhaus6",
    name: "Spamhaus DROP IPv6",
    url: "https://www.spamhaus.org/drop/drop_v6.json",
  },
  {
    key: "firehol1",
    name: "FireHOL level 1",
    url: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level1.netset",
  },
  {
    key: "firehol2",
    name: "FireHOL level 2",
    url: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level2.netset",
  },
  {
    key: "firehol3",
    name: "FireHOL level 3",
    url: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/firehol_level3.netset",
  },
  {
    key: "blocklistde",
    name: "blocklist.de",
    url: "https://lists.blocklist.de/lists/all.txt",
  },
  {
    key: "tor4",
    name: "Tor exit nodes IPv4",
    url: "https://raw.githubusercontent.com/firehol/blocklist-ipsets/master/tor_exits.ipset",
  },
  {
    key: "tor",
    name: "Tor exit nodes IPv4+IPv6",
    url: "https://raw.githubusercontent.com/SecOps-Institute/Tor-IP-Addresses/master/tor-exit-nodes.lst",
  },
] as const;

type ListUse = NonNullable<IpList["use"]>;
type Props = {
  counters?: Record<string, number>;
  geoError?: string;
  asnError?: string;
  exceptionsError?: string;
  listErrors?: Record<string, string>;
} & {
  geo: string[];
  onGeoChange?: (value: string[]) => void;
  asns: number[];
  badAsns: string[];
  onAsnsChange?: (value: number[], bad: string[]) => void;
  lists: IpList[];
  onListsChange?: (value: IpList[]) => void;
  exceptions: string[];
  onExceptionsChange?: (value: string[]) => void;
  acmeUntil?: string;
  trustedOff: boolean;
  onTrustedOffChange?: (value: boolean) => void;
  trusted?: FirewallTrustedBots;
  refs?: Omit<ListRefs, "exceptions">;
};
export default function FwIntel({
  counters,
  geoError,
  asnError,
  exceptionsError,
  listErrors,
  geo,
  onGeoChange,
  asns,
  badAsns,
  onAsnsChange,
  lists,
  onListsChange,
  exceptions,
  onExceptionsChange,
  acmeUntil,
  trustedOff,
  onTrustedOffChange,
  trusted,
  refs,
}: Props) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const status = useQuery({
    queryKey: ["firewall-lists"],
    queryFn: async () => (await listFirewallLists()).data.items,
    refetchInterval: (q) =>
      q.state.data?.some((l) => !l.disabled && !l.updated_at && !l.error) ? 3000 : false,
  });
  const byId = new Map((status.data ?? []).map((l) => [l.id, l]));
  function dropException(i: number) {
    const id = lists[i]?.id;
    if (id && exceptions.includes(`@list:${id}`))
      onExceptionsChange?.(exceptions.filter((e) => e !== `@list:${id}`));
  }
  function setUse(i: number, use: ListUse) {
    if (use !== "source") dropException(i);
    onListsChange?.(lists.map((l, x) => (x === i ? { ...l, use } : l)));
  }
  const suggestions = sourceSuggestions(ruleSourceLists(lists), sourceGroups(tx), countryName);
  const [picker, setPicker] = useState(false);
  const allCountries = COUNTRY_CODES.map((code) => ({
    code,
    name: countryName(code),
  })).sort((a, b) => a.name.localeCompare(b.name));
  function toggleCountry(code: string) {
    onGeoChange?.(geo.includes(code) ? geo.filter((c) => c !== code) : [...geo, code].sort());
  }
  function changeAsns(tags: string[]) {
    const next = new Set(tags.flatMap((s) => asnNumber(s) ?? []));
    onAsnsChange?.(
      [...next].sort((a, b) => a - b),
      tags.filter((s) => !asnNumber(s)),
    );
  }
  const presets = PRESETS.filter((p) => !lists.some((l) => l.url === p.url));
  function addList(name: string, url: string, use?: ListUse) {
    const u = url.trim();
    if (!name.trim() || !/^https:\/\/\S+$/.test(u)) return t("firewall.intel.listInvalid");
    if (u === (trusted?.url || TRUSTED_BOTS_URL)) return t("firewall.intel.listBuiltin");
    if (lists.some((l) => l.url === u)) return t("firewall.intel.listDuplicate");
    onListsChange?.([...lists, { name: name.trim(), url: u, ...(use ? { use } : {}) }]);
    return "";
  }
  function removeList(i: number) {
    dropException(i);
    onListsChange?.(lists.filter((_, j) => j !== i));
  }
  function setDisabled(i: number, on: boolean) {
    if (!on) dropException(i);
    onListsChange?.(lists.map((l, j) => (j === i ? { ...l, disabled: !on || undefined } : l)));
  }
  function listLine(l: ListStatus) {
    const parts: string[] = [t("firewall.intel.entries", { n: l.entries.toLocaleString() })];
    if (l.skipped) parts.push(t("firewall.intel.skipped", { n: l.skipped.toLocaleString() }));
    if (l.updated_at) parts.push(formatRelative(l.updated_at));
    if (l.signed_at) parts.push(t("firewall.intel.signed", { time: formatRelative(l.signed_at) }));
    return parts.join(" · ");
  }
  function usageText(used: ListRef[]) {
    if (!used.length) return t("firewall.intel.notUsed");
    const text = used
      .map((r) =>
        r.kind === "access"
          ? t("firewall.intel.usedAccess", { name: r.name })
          : r.kind === "rule"
            ? t("firewall.intel.usedRule", { n: r.n })
            : r.kind === "outbound"
              ? t("firewall.intel.usedOutbound")
              : t("firewall.intel.usedExceptions"),
      )
      .join(", ");
    return text.charAt(0).toUpperCase() + text.slice(1);
  }
  const [updating, setUpdating] = useState(false);
  async function updateNow() {
    setUpdating(true);
    try {
      const { data } = await updateFirewallLists();
      qc.setQueryData(["firewall-lists"], data.items);
      const failed = data.items.filter((l) => l.error);
      if (failed.length)
        notifyError(new Error(failed.map((l) => `${l.name}: ${l.error}`).join("\n")));
      else notifySuccess(t("firewall.intel.updated"));
    } catch (err) {
      notifyError(err);
    } finally {
      setUpdating(false);
    }
  }
  const rows = lists.map((l, i) => ({ l, i }));
  const blockRows = rows.filter((r) => r.l.use !== "source");
  const sourceRows = rows.filter((r) => r.l.use === "source");
  function listRow(l: IpList, i: number) {
    const source = l.use === "source";
    const st = l.id ? byId.get(l.id) : undefined;
    const used = source && l.id ? listRefs(l.id, { ...refs, exceptions }) : [];
    const usage = source ? usageText(used) : "";
    return (
      <div
        key={l.id ?? l.url}
        data-testid={source ? "source-list" : "block-list"}
        className="border-accent grid grid-cols-[auto_minmax(0,1fr)_auto] items-center gap-3 border-b py-2.5 pr-2.5 pl-4 last:border-b-0 sm:grid-cols-[auto_minmax(0,1fr)_180px_160px_auto]"
      >
        <Switch
          checked={!l.disabled}
          aria-label={l.name}
          onCheckedChange={(v) => setDisabled(i, v)}
        />
        <div className="flex min-w-0 flex-col gap-0.5">
          <span className="truncate text-sm font-medium">{l.name}</span>
          <span className="text-muted-foreground truncate font-mono text-xs">{l.url}</span>
          {source ? (
            <span className="text-muted-foreground truncate text-xs sm:hidden">{usage}</span>
          ) : null}
          {st?.error ? (
            <span className="text-destructive-fg truncate text-xs">{st.error}</span>
          ) : null}
          {listErrors?.[i] ? (
            <span className="text-destructive-fg text-xs">{listErrors[i]}</span>
          ) : null}
        </div>
        <span className="text-muted-foreground hidden text-xs sm:block">
          {!st
            ? t("firewall.intel.afterApply")
            : st.updated_at
              ? listLine(st)
              : t("firewall.intel.notLoaded")}
        </span>
        <span
          data-testid={source ? "source-usage" : undefined}
          className={
            source
              ? "text-muted-foreground hidden truncate text-xs sm:block"
              : "text-muted-foreground hidden text-right text-xs tabular-nums sm:block"
          }
        >
          {source
            ? usage
            : l.id && counters
              ? t("firewall.packets", { n: compact(counters[`list:${l.id}`] ?? 0) })
              : ""}
        </span>
        <DropdownMenu>
          <ActionsTrigger label={`${l.name}: ${t("common.actions")}`} />
          <DropdownMenuContent align="end">
            <DropdownMenuItem
              disabled={source && used.some((r) => r.kind !== "exceptions")}
              onClick={() => {
                setUse(i, source ? "block" : "source");
              }}
            >
              <ArrowRightLeft />
              {t(source ? "firewall.intel.toBlock" : "firewall.intel.toSources")}
            </DropdownMenuItem>
            <DropdownMenuItem
              variant="destructive"
              onClick={() => {
                removeList(i);
              }}
            >
              <Trash2 />
              {t("common.delete")}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </div>
    );
  }
  return (
    <>
      {(geo.length > 0 ||
        asns.length > 0 ||
        lists.some((l) => !l.disabled && l.use !== "source")) && (
        <Alert data-testid="acme-window-note">
          <Info />
          <AlertDescription className="text-pretty">
            {acmeUntil
              ? t("firewall.intel.acmeOpen", { time: formatTime(acmeUntil) })
              : t("firewall.intel.acmeNote")}
          </AlertDescription>
        </Alert>
      )}
      <FormSection
        title={t("firewall.intel.geoTitle")}
        description={t("firewall.intel.geoHint")}
        bodyClass="gap-3"
        action={
          <Popover open={picker} onOpenChange={setPicker}>
            <PopoverTrigger render={<Button variant="outline" />}>
              <Plus />
              {t("firewall.intel.addCountry")}
            </PopoverTrigger>
            <PopoverContent align="end" className="w-[300px] p-0">
              <Command>
                <CommandInput placeholder={t("firewall.intel.searchCountry")} />
                <CommandList>
                  <CommandEmpty>{t("firewall.intel.noCountry")}</CommandEmpty>
                  <CommandGroup>
                    {allCountries.map((c) => (
                      <CommandItem
                        key={c.code}
                        value={`${c.code} ${c.name}`}
                        onSelect={() => {
                          toggleCountry(c.code);
                        }}
                      >
                        <span className="w-6 font-mono text-xs">{c.code}</span>
                        <span className="flex-1 truncate">{c.name}</span>
                        {geo.includes(c.code) ? (
                          <Badge variant="destructive">{t("firewall.intel.blocked")}</Badge>
                        ) : null}
                      </CommandItem>
                    ))}
                  </CommandGroup>
                </CommandList>
              </Command>
            </PopoverContent>
          </Popover>
        }
      >
        {geo.length ? (
          <div className="flex flex-wrap items-center gap-1.5">
            {geo.map((code) => (
              <Chip
                key={code}
                variant="secondary"
                aria-label={`${countryName(code)}: ${t("common.delete")}`}
                onClick={() => {
                  toggleCountry(code);
                }}
              >
                <span className="font-mono font-medium">{code}</span>
                {countryName(code)}
                <X className="text-muted-foreground" />
              </Chip>
            ))}
          </div>
        ) : (
          <p className="text-muted-foreground text-sm">{t("firewall.intel.geoNone")}</p>
        )}
        {geoError ? <FieldError>{geoError}</FieldError> : null}
        {geo.length ? (
          <span className="text-muted-foreground text-xs">
            {t("firewall.intel.geoCount", { count: geo.length })}
            {counters?.geo ? (
              <>
                {" · "}
                {t("firewall.intel.dropped24", { n: compact(counters.geo) })}
              </>
            ) : null}
          </span>
        ) : null}
      </FormSection>
      <FormSection
        title={t("firewall.intel.asnTitle")}
        description={t("firewall.intel.asnHint")}
        bodyClass="gap-3"
      >
        <Field data-invalid={!!asnError || badAsns.length > 0 || undefined}>
          <SourceTags
            value={[...asns.map((n) => `AS${n}`), ...badAsns]}
            onValueChange={changeAsns}
            options={[]}
            label={(s) => s}
            convert={(s) => {
              const n = asnNumber(s);
              return n ? `AS${n}` : s;
            }}
            placeholder="AS64496"
            aria-label={t("firewall.intel.asnTitle")}
          />
          {badAsns.map((value) => (
            <FieldError key={value}>{t("firewall.intel.asnInvalid", { value })}</FieldError>
          ))}
          {asnError ? <FieldError>{asnError}</FieldError> : null}
        </Field>
        {asns.length ? (
          <span className="text-muted-foreground text-xs">
            {t("firewall.intel.asnCount", { count: asns.length })}
            {counters?.asn ? (
              <>
                {" · "}
                {t("firewall.intel.dropped24", { n: compact(counters.asn) })}
              </>
            ) : null}
          </span>
        ) : null}
      </FormSection>
      <FormSection
        title={t("firewall.intel.listsTitle")}
        description={t("firewall.intel.listsHint")}
        bodyClass="gap-0 p-0"
        action={
          <Button variant="outline" disabled={updating || !status.data?.length} onClick={updateNow}>
            {updating ? <Spinner swap /> : <RefreshCw />}
            {t("firewall.intel.updateNow")}
          </Button>
        }
      >
        {blockRows.length ? (
          <div className="border-b">{blockRows.map((r) => listRow(r.l, r.i))}</div>
        ) : null}
        <div className="flex flex-col gap-3 p-4">
          {presets.length ? (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-muted-foreground text-xs">{t("firewall.intel.presets")}</span>
              {presets.map((p) => (
                <Tooltip key={p.url}>
                  <TooltipTrigger
                    render={
                      <Chip
                        onClick={() => {
                          addList(p.name, p.url);
                        }}
                      />
                    }
                  >
                    <Plus />
                    {p.name}
                  </TooltipTrigger>
                  <TooltipContent>{t(`firewall.intel.presetNotes.${p.key}`)}</TooltipContent>
                </Tooltip>
              ))}
            </div>
          ) : null}
          <ListForm
            testId="block-list-form"
            placeholder="https://example.com/blocklist.txt"
            submit={t("firewall.intel.addList")}
            onAdd={(name, url) => addList(name, url)}
          />
          <CronTaskLink task="firewall.lists" className="self-start text-xs" />
        </div>
      </FormSection>
      <FormSection
        title={t("firewall.intel.exceptionsTitle")}
        description={t("firewall.intel.exceptionsHint")}
        bodyClass="gap-0 p-0"
      >
        <SettingRow
          label={t("firewall.intel.trustedSwitch")}
          htmlFor="fw-trusted-bots"
          hint={t("firewall.intel.trustedSwitchHint")}
          below={trustedOff ? null : <TrustedStatus trusted={trusted} />}
        >
          <Switch
            id="fw-trusted-bots"
            checked={!trustedOff}
            onCheckedChange={(v) => onTrustedOffChange?.(!v)}
          />
        </SettingRow>
        <Field data-invalid={!!exceptionsError || undefined} className="border-t p-4">
          <FieldLabel>{t("firewall.intel.exceptionsField")}</FieldLabel>
          <SourceTags
            value={exceptions}
            onValueChange={onExceptionsChange}
            options={suggestions}
            label={(s) => tagLabel(s, lists, countryName)}
            convert={asnTag}
            placeholder="203.0.113.5"
            aria-label={t("firewall.intel.exceptionsField")}
          />
          <FieldDescription>{t("firewall.intel.exceptionsFieldHint")}</FieldDescription>
          {exceptionsError ? <FieldError>{exceptionsError}</FieldError> : null}
        </Field>
      </FormSection>
      <FormSection
        title={t("firewall.intel.sourcesTitle")}
        description={t("firewall.intel.sourcesHint")}
        bodyClass="gap-0 p-0"
      >
        {sourceRows.length ? (
          <div className="border-b">{sourceRows.map((r) => listRow(r.l, r.i))}</div>
        ) : null}
        <div className="p-4">
          <ListForm
            testId="source-list-form"
            placeholder="https://example.com/ranges.txt"
            submit={t("firewall.intel.addSource")}
            onAdd={(name, url) => addList(name, url, "source")}
          />
        </div>
      </FormSection>
    </>
  );
}

function ListForm({
  testId,
  placeholder,
  submit,
  onAdd,
}: {
  testId: string;
  placeholder: string;
  submit: string;
  onAdd: (name: string, url: string) => string;
}) {
  const { t } = useTranslation();
  const [form, updateForm] = useImmer({ name: "", url: "" });
  const [error, setError] = useState("");
  return (
    <form
      data-testid={testId}
      onSubmit={(e) => {
        e.preventDefault();
        const err = onAdd(form.name, form.url);
        setError(err);
        if (!err)
          updateForm((d) => {
            Object.assign(d, { name: "", url: "" });
          });
      }}
      className="flex flex-wrap items-center gap-2"
    >
      <Input
        value={form.name}
        onChange={(e) =>
          updateForm((d) => {
            d.name = e.target.value;
          })
        }
        maxLength={64}
        aria-label={t("firewall.intel.listName")}
        placeholder={t("firewall.intel.listName")}
        className="w-48"
      />
      <Input
        value={form.url}
        onChange={(e) =>
          updateForm((d) => {
            d.url = e.target.value;
          })
        }
        maxLength={512}
        aria-label="URL"
        aria-invalid={!!error || undefined}
        placeholder={placeholder}
        className="min-w-56 flex-1 font-mono"
      />
      <Button type="submit" variant="outline">
        <Plus />
        {submit}
      </Button>
      {error ? <FieldError className="w-full text-sm">{error}</FieldError> : null}
    </form>
  );
}

function TrustedStatus({ trusted }: { trusted?: FirewallTrustedBots }) {
  const { t } = useTranslation();
  if (!trusted) return null;
  if (trusted.needed && trusted.error)
    return (
      <p data-testid="trusted-bots-status" className="text-destructive-fg text-sm text-pretty">
        {t(trusted.entries ? "firewall.intel.trustedStale" : "firewall.intel.trustedError", {
          error: trusted.error,
        })}
      </p>
    );
  const text = !trusted.needed
    ? t("firewall.intel.trustedIdle")
    : trusted.entries && trusted.updated_at
      ? t("firewall.intel.trustedLoaded", {
          n: trusted.entries.toLocaleString(),
          time: formatRelative(trusted.updated_at),
        })
      : t("firewall.intel.trustedPending");
  return (
    <p data-testid="trusted-bots-status" className="text-muted-foreground text-sm text-pretty">
      {text}
    </p>
  );
}
