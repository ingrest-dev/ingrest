import { useRef, useState, type ReactNode } from "react";
import { ShieldAlert } from "lucide-react";
import { useTranslation } from "react-i18next";
import { useQueryClient } from "@tanstack/react-query";
import { setContainerUpdatePolicy, type ContainerUpdateItem } from "@/api/gen";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import I18nT from "@/components/I18nT";
import { TextLink } from "@/components/kit/text-button";
import { formatRelative } from "@/composables/datetime";
import { notifyError } from "@/composables/feedback";
import { cn } from "@/lib/utils";
import { withSudo } from "@/composables/sudo";
import { updatesQuery } from "./ctr";

type Follow = ContainerUpdateItem["follow"];
type When = ContainerUpdateItem["when"];

export function shortDigest(d?: string) {
  return d ? d.replace("sha256:", "").slice(0, 7) : "—";
}

export function updateTarget(it: ContainerUpdateItem) {
  return it.kind === "digest" ? shortDigest(it.remote_digest) : (it.target_tag ?? "");
}

export default function UpdatePolicy({
  item,
  window,
}: {
  item: ContainerUpdateItem;
  window?: string;
}) {
  const { t } = useTranslation();
  const qc = useQueryClient();
  const follows: Follow[] = ["digest", "security", "patch", "minor"];
  const whens: When[] = ["notify", "window"];
  const whenLabel = (v: When) =>
    v === "notify"
      ? t("updates.notify")
      : t("updates.windowAt", { at: (window ?? "03:00").split("–")[0] });
  const [draft, setDraft] = useState<{ when: When; follow: Follow } | null>(null);
  const seq = useRef(0);
  const shown = draft ?? { when: item.when, follow: item.follow };
  async function save(when: When, follow: Follow) {
    if (when === shown.when && follow === shown.follow) return;
    const mine = ++seq.current;
    setDraft({ when, follow });
    try {
      await withSudo(() =>
        setContainerUpdatePolicy({ path: { id: item.id }, body: { when, follow } }),
      );
      await qc.invalidateQueries({ queryKey: updatesQuery().queryKey });
    } catch (err) {
      notifyError(err);
    } finally {
      if (seq.current === mine) setDraft(null);
    }
  }
  return (
    <div className="flex flex-wrap items-center gap-2">
      <Select value={shown.follow} onValueChange={(v) => void save(shown.when, v as Follow)}>
        <SelectTrigger className="min-w-40" aria-label={t("updates.followOf", { name: item.name })}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {follows.map((v) => (
            <SelectItem key={v} value={v} hint={t(`updates.followHint.${v}`)}>
              {t(`updates.follow.${v}`)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <Select value={shown.when} onValueChange={(v) => void save(v as When, shown.follow)}>
        <SelectTrigger className="min-w-36" aria-label={t("updates.whenOf", { name: item.name })}>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {whens.map((v) => (
            <SelectItem key={v} value={v}>
              {whenLabel(v)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </div>
  );
}

export function UpdateNotes({
  item,
  className,
}: {
  item: ContainerUpdateItem;
  className?: string;
}) {
  const { t } = useTranslation();
  const notes: { key: string; node: ReactNode }[] = [];
  const add = (key: string, node: ReactNode) => notes.push({ key, node });
  if (item.kind === "security" && item.security_fixes)
    add(
      "security",
      <span className="flex items-center gap-1.5">
        <ShieldAlert className="text-warning-fg size-3.5 shrink-0" />
        {item.security_checked_at
          ? t("updates.securityFixes", {
              count: item.security_fixes,
              at: formatRelative(item.security_checked_at),
            })
          : t("updates.securityFixesNoDate", { count: item.security_fixes })}
      </span>,
    );
  if (item.follow !== "digest" && item.tag_note === "library")
    add(
      "note",
      <I18nT
        keypath="updates.tagNote.library"
        values={{ library: <TextLink to="/library">{t("nav.library")}</TextLink> }}
      />,
    );
  else if (item.follow !== "digest" && item.tag_note === "compose")
    add("note", t("updates.tagNote.compose"));
  else if (item.follow !== "digest" && item.tag_note === "unapplied")
    add("note", t("updates.tagNote.unapplied"));
  else if (item.follow !== "digest" && item.tag_note)
    add("note", t("updates.tagNote.not_version", { tag: item.tag ?? "" }));
  if (item.newest_tag && item.newest_tag !== item.target_tag)
    add("newest", t("updates.newest", { tag: item.newest_tag }));
  const skipped = item.skipped?.filter((s) => !s.includes("@")) ?? [];
  if (skipped.length) add("skipped", t("updates.skipped", { tags: skipped.join(", ") }));
  if (item.kind === "digest" && item.skipped?.some((s) => s.includes("@")))
    add("held", t("updates.held"));
  if (item.tags_error) add("tags", t("updates.tagsError", { error: item.tags_error }));
  if (item.security_error) add("scan", t("updates.securityError", { error: item.security_error }));
  if (!notes.length) return null;
  return (
    <span className={cn("text-muted-foreground flex flex-col gap-0.5", className)}>
      {notes.map((n) => (
        <span key={n.key} className="wrap-anywhere">
          {n.node}
        </span>
      ))}
    </span>
  );
}
