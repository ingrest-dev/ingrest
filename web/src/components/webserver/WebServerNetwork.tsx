import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
import { useQuery } from "@tanstack/react-query";
import FormSection from "@/components/FormSection";
import SegmentedControl from "@/components/SegmentedControl";
import SettingRow from "@/components/SettingRow";
import { ErrorAlert } from "@/components/kit/alert";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { queries } from "@/queries";
import { useTuning } from "./tuning";
import WebServerResolver from "./WebServerResolver";

type Props = Record<string, never>;
export default function WebServerNetwork(_props: Props) {
  const { t } = useTranslation();
  const { draft, setDraft, message, inFile, fileNote } = useTuning();
  const status = useQuery(queries.webServer());
  const ipv6Options = (["auto", "on", "off"] as const).map((v) => ({
    value: v,
    label: t(`webserver.tuning.ipv6Modes.${v}`),
  }));
  const ipv6Hint = (() => {
    const st = status.data;
    if (!st) return t("webserver.tuning.ipv6Hint");
    return `${t("webserver.tuning.ipv6Hint")} ${t(st.host_ipv6 ? "webserver.tuning.ipv6Found" : "webserver.tuning.ipv6Missing")}`;
  })();
  const defaults = (["stub", "close", "reject"] as const).map((v) => ({
    value: v,
    label: t(`webserver.defaultServer.${v}`),
    hint: t(`webserver.defaultServer.${v}Hint`),
  }));
  return (
    <div className="flex flex-col gap-6">
      {message && <ErrorAlert>{message}</ErrorAlert>}
      {!draft ? (
        <Skeleton className="h-64 rounded-lg" />
      ) : (
        <>
          <FormSection
            title={t("webserver.defaultServer.title")}
            description={t("webserver.defaultServer.hint")}
          >
            {fileNote("default_server") && (
              <p className="text-warning-fg text-sm">{fileNote("default_server")}</p>
            )}
            <RadioGroup
              value={draft.default_server}
              onValueChange={(v) =>
                setDraft((d) => d && { ...d, default_server: v as typeof d.default_server })
              }
              disabled={inFile("default_server")}
              className="gap-2"
            >
              {defaults.map((o) => (
                <label
                  key={o.value}
                  htmlFor={`default-server-${o.value}`}
                  className={cn([
                    "choice flex cursor-pointer items-start gap-3 rounded-lg border px-4 py-3",
                    draft.default_server === o.value && "choice-on",
                  ])}
                >
                  <RadioGroupItem
                    id={`default-server-${o.value}`}
                    value={o.value}
                    className="mt-0.5"
                  />
                  <span className="flex flex-col gap-0.5">
                    <span className="text-sm font-medium">{o.label}</span>
                    <span className="text-muted-foreground text-sm">{o.hint}</span>
                  </span>
                </label>
              ))}
            </RadioGroup>
          </FormSection>
          <FormSection
            title={t("webserver.tuning.protocolTitle")}
            description={t("webserver.tuning.protocolHint")}
            bodyClass="gap-0 p-0 divide-y"
          >
            <SettingRow label="IPv6" hint={ipv6Hint} note={fileNote("ipv6")}>
              <SegmentedControl
                value={draft.ipv6 ?? "auto"}
                options={ipv6Options}
                disabled={inFile("ipv6")}
                onValueChange={(v) => setDraft((d) => d && { ...d, ipv6: v })}
              />
            </SettingRow>
            <SettingRow
              label="server_tokens"
              hint={t("webserver.tuning.serverTokens")}
              htmlFor="tuning-server-tokens"
              note={fileNote("server_tokens")}
              mono
            >
              <Switch
                id="tuning-server-tokens"
                checked={draft.server_tokens}
                onCheckedChange={(v) => setDraft((d) => d && { ...d, server_tokens: v })}
                disabled={inFile("server_tokens")}
              />
            </SettingRow>
            <SettingRow
              label="HTTP/3 (QUIC)"
              hint={t("webserver.tuning.quic")}
              htmlFor="tuning-quic"
            >
              <Switch
                id="tuning-quic"
                checked={draft.quic}
                onCheckedChange={(v) => setDraft((d) => d && { ...d, quic: v })}
              />
            </SettingRow>
            <SettingRow
              label="quic_bpf"
              hint={t("webserver.tuning.quicBpf")}
              htmlFor="tuning-quic-bpf"
              mono
            >
              <Switch
                id="tuning-quic-bpf"
                checked={!!draft.quic_bpf}
                onCheckedChange={(v) => setDraft((d) => d && { ...d, quic_bpf: v })}
                disabled={!draft.quic && !draft.quic_bpf}
              />
            </SettingRow>
          </FormSection>
        </>
      )}
      <WebServerResolver />
    </div>
  );
}
