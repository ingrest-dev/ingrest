import { useTranslation } from "react-i18next";
import FormSection from "@/components/FormSection";
import SegmentedControl from "@/components/SegmentedControl";
import SettingRow from "@/components/SettingRow";
import { ErrorAlert } from "@/components/kit/alert";
import { Input } from "@/components/ui/input";
import {
  InputGroup,
  InputGroupAddon,
  InputGroupInput,
  InputGroupText,
} from "@/components/ui/input-group";
import { Skeleton } from "@/components/ui/skeleton";
import { Switch } from "@/components/ui/switch";
import { useQuery } from "@tanstack/react-query";
import { queries } from "@/queries";
import CompressionFields from "./CompressionFields";
import { useTuning } from "./tuning";

type NumKey =
  | "connections"
  | "rlimit_nofile"
  | "keepalive_timeout"
  | "ssl_session_cache"
  | "open_file_cache";
type BoolKey = "multi_accept" | "reuseport" | "sendfile";
type Row =
  | {
      kind: "num";
      key: NumKey;
      label: string;
      hint: string;
      unit?: string;
    }
  | {
      kind: "bool";
      key: BoolKey;
      label: string;
      hint: string;
    };
type Props = Record<string, never>;
export default function WebServerPerformance(_props: Props) {
  const { t } = useTranslation();
  const { draft, setDraft, errors, message, inFile, fileNote } = useTuning();
  const webServer = useQuery({ ...queries.webServer(), staleTime: 60_000 });
  const modules = webServer.data?.settings.modules ?? [];
  const algos = ["gzip", ...["brotli", "zstd"].filter((m) => modules.includes(m))];
  const workerOptions = (() => {
    const list = [0, 1, 2, 4, 8];
    const cur = draft?.workers ?? 0;
    if (!list.includes(cur)) list.push(cur);
    return list.map((v) => ({
      value: v,
      label: v ? String(v) : "auto",
    }));
  })();
  const workers: Row[] = [
    {
      kind: "num",
      key: "connections",
      label: "worker_connections",
      hint: t("webserver.tuning.hints.connections"),
    },
    {
      kind: "num",
      key: "rlimit_nofile",
      label: "worker_rlimit_nofile",
      hint: t("webserver.tuning.hints.rlimit"),
    },
    {
      kind: "bool",
      key: "multi_accept",
      label: "multi_accept",
      hint: t("webserver.tuning.multiAccept"),
    },
    {
      kind: "bool",
      key: "reuseport",
      label: "reuseport",
      hint: t("webserver.tuning.reuseport"),
    },
  ];
  const files: Row[] = [
    {
      kind: "num",
      key: "keepalive_timeout",
      label: "keepalive_timeout",
      hint: t("webserver.tuning.hints.keepalive"),
      unit: t("webserver.tuning.seconds"),
    },
    {
      kind: "num",
      key: "ssl_session_cache",
      label: "ssl_session_cache",
      hint: t("webserver.tuning.hints.sslCache"),
      unit: t("webserver.tuning.mib"),
    },
    {
      kind: "num",
      key: "open_file_cache",
      label: "open_file_cache",
      hint: t("webserver.tuning.hints.openFileCache"),
      unit: t("webserver.tuning.files"),
    },
    {
      kind: "bool",
      key: "sendfile",
      label: "sendfile + tcp_nopush",
      hint: t("webserver.tuning.sendfile"),
    },
  ];
  function setNumber(key: NumKey, v: string | number) {
    setDraft((d) => d && { ...d, [key]: Number(v) || 0 });
  }
  function setBool(key: BoolKey, v: boolean) {
    setDraft((d) => d && { ...d, [key]: v });
  }
  const row = (r: Row, d: NonNullable<typeof draft>) =>
    r.kind === "num" ? (
      <SettingRow
        key={r.key}
        label={r.label}
        hint={r.hint}
        htmlFor={`tuning-${r.key}`}
        error={errors[r.key]}
        note={fileNote(r.key)}
        mono
      >
        {r.unit ? (
          <InputGroup className="w-32">
            <InputGroupInput
              id={`tuning-${r.key}`}
              disabled={inFile(r.key)}
              value={d[r.key]}
              inputMode="numeric"
              onChange={(e) => setNumber(r.key, e.target.value)}
              className="font-mono tabular-nums"
            />
            <InputGroupAddon align="inline-end">
              <InputGroupText>{r.unit}</InputGroupText>
            </InputGroupAddon>
          </InputGroup>
        ) : (
          <Input
            id={`tuning-${r.key}`}
            disabled={inFile(r.key)}
            value={d[r.key]}
            inputMode="numeric"
            onChange={(e) => setNumber(r.key, e.target.value)}
            className="w-32 tabular-nums font-mono"
          />
        )}
      </SettingRow>
    ) : (
      <SettingRow
        key={r.key}
        label={r.label}
        hint={r.hint}
        htmlFor={`tuning-${r.key}`}
        note={fileNote(r.key)}
        mono
      >
        <Switch
          id={`tuning-${r.key}`}
          checked={d[r.key]}
          onCheckedChange={(v) => setBool(r.key, v)}
          disabled={inFile(r.key)}
        />
      </SettingRow>
    );
  return (
    <div className="flex flex-col gap-6">
      {message && <ErrorAlert>{message}</ErrorAlert>}
      {!draft ? (
        <Skeleton className="h-80 rounded-lg" />
      ) : (
        <>
          <FormSection
            title={t("webserver.tuning.workersTitle")}
            description={t("webserver.tuning.workersHint")}
            bodyClass="gap-0 p-0 divide-y"
          >
            <SettingRow
              label="worker_processes"
              hint={t("webserver.tuning.workers")}
              note={fileNote("workers")}
              mono
            >
              <SegmentedControl
                value={draft.workers}
                onValueChange={(v) => setDraft((d) => d && { ...d, workers: Number(v) })}
                options={workerOptions}
                disabled={inFile("workers")}
              />
            </SettingRow>
            {workers.map((r) => row(r, draft))}
          </FormSection>
          <FormSection
            title={t("webserver.tuning.filesTitle")}
            description={t("webserver.tuning.filesHint")}
            bodyClass="gap-0 p-0 divide-y"
          >
            {files.map((r) => row(r, draft))}
            <SettingRow
              label="access_log buffer"
              hint={t("webserver.tuning.logBuffer")}
              note={fileNote("log_buffer")}
              mono
            >
              <SegmentedControl
                value={draft.log_buffer ?? "1s"}
                onValueChange={(v) =>
                  setDraft((d) => d && { ...d, log_buffer: v as NonNullable<typeof d.log_buffer> })
                }
                options={(["off", "1s", "5s", "60s"] as const).map((v) => ({
                  value: v,
                  label: v === "off" ? t("webserver.tuning.logBufferOff") : v,
                }))}
                disabled={inFile("log_buffer")}
              />
            </SettingRow>
          </FormSection>
          <FormSection
            title={t("webserver.compression.title")}
            description={t("webserver.compression.hint")}
          >
            <CompressionFields
              id="tuning-compression"
              value={draft.compression}
              onValueChange={(v) => setDraft((d) => d && { ...d, compression: v })}
              algos={algos}
              errors={errors}
              prefix="compression"
            />
          </FormSection>
        </>
      )}
    </div>
  );
}
