import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { CircleAlert, CircleX, ShieldCheck } from "lucide-react";
import type { BackupStorageProtection } from "@/api/gen";
import CodeView from "@/components/CodeView";
import { Alert, AlertDescription, AlertTitle } from "@/components/kit/alert";
import { Dynamic } from "@/lib/dynamic";
import { formatBytes } from "@/components/containers/ctr";

const historyDays = 30;

function protectionPolicy(bucket: string) {
  const name = bucket.split("/")[0] || "BUCKET";
  return JSON.stringify(
    {
      Version: "2012-10-17",
      Statement: [
        {
          Effect: "Allow",
          Action: [
            "s3:ListBucket",
            "s3:ListBucketVersions",
            "s3:ListBucketMultipartUploads",
            "s3:GetBucketLocation",
            "s3:GetBucketVersioning",
            "s3:GetLifecycleConfiguration",
            "s3:GetBucketPolicy",
          ],
          Resource: `arn:aws:s3:::${name}`,
        },
        {
          Effect: "Allow",
          Action: [
            "s3:GetObject",
            "s3:GetObjectVersion",
            "s3:PutObject",
            "s3:DeleteObject",
            "s3:AbortMultipartUpload",
            "s3:ListMultipartUploadParts",
          ],
          Resource: `arn:aws:s3:::${name}/*`,
        },
        {
          Effect: "Deny",
          Action: [
            "s3:DeleteObjectVersion",
            "s3:PutLifecycleConfiguration",
            "s3:PutBucketVersioning",
            "s3:PutBucketPolicy",
            "s3:DeleteBucketPolicy",
            "s3:PutBucketObjectLockConfiguration",
            "s3:BypassGovernanceRetention",
            "s3:DeleteBucket",
          ],
          Resource: [`arn:aws:s3:::${name}`, `arn:aws:s3:::${name}/*`],
        },
      ],
    },
    null,
    2,
  );
}

export function ProtectionSetup({ bucket }: { bucket: string }) {
  const { t } = useTranslation();
  return (
    <div className="flex flex-col gap-3 text-sm">
      <ol className="text-muted-foreground flex list-decimal flex-col gap-1.5 pl-5">
        <li>{t("backups.protection.stepVersioning")}</li>
        <li>{t("backups.protection.stepLifecycle", { days: historyDays })}</li>
        <li>{t("backups.protection.stepKey")}</li>
      </ol>
      <CodeView
        text={protectionPolicy(bucket)}
        language="json"
        lineNumbers={false}
        maxHeight="16rem"
      />
      <p className="text-muted-foreground">{t("backups.protection.checkHint")}</p>
    </div>
  );
}

export function protectionSummary(t: TFunction, p: BackupStorageProtection) {
  const parts: string[] = [
    p.history_days
      ? t("backups.protection.history", { days: p.history_days })
      : t("backups.protection.historyForever"),
  ];
  const size = formatBytes(p.hidden_bytes);
  if (p.hidden_bytes)
    parts.push(
      p.hidden_partial
        ? t("backups.protection.hiddenAtLeast", { size })
        : t("backups.protection.hidden", { size }),
    );
  return parts.join(" · ");
}

export function ProtectionResult({ protection }: { protection: BackupStorageProtection }) {
  const { t } = useTranslation();
  const ok = protection.state === "ok";
  const icon = ok ? ShieldCheck : protection.state === "error" ? CircleAlert : CircleX;
  const variant =
    !ok && protection.state !== "error"
      ? "destructive"
      : ok && !protection.problems.length
        ? "default"
        : "warning";
  return (
    <Alert variant={variant}>
      <Dynamic is={icon} />
      <AlertTitle>{t(`backups.protection.state.${protection.state}`)}</AlertTitle>
      <AlertDescription className="flex flex-col gap-1.5">
        {protection.error ? <span className="break-words">{protection.error}</span> : null}
        {ok ? <span>{protectionSummary(t, protection)}</span> : null}
        {protection.problems.length ? (
          <ul className="flex flex-col gap-1">
            {protection.problems.map((p) => (
              <li key={p.code + (p.detail ?? "")} className="flex items-start gap-1.5">
                <Dynamic
                  is={p.blocker ? CircleX : CircleAlert}
                  className="mt-0.5 size-3.5 shrink-0"
                />
                <span>
                  {t(`backups.protection.problems.${p.code}`, { detail: p.detail ?? "" })}
                </span>
              </li>
            ))}
          </ul>
        ) : null}
      </AlertDescription>
    </Alert>
  );
}
