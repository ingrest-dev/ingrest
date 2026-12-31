import { useTranslation } from "react-i18next";
import { useImmer } from "use-immer";
import FormActions from "@/components/FormActions";
import { useState } from "react";
import AccountPicker from "@/components/files/AccountPicker";
import { useQuery } from "@tanstack/react-query";
import { chmodFiles, chownFiles, getFileOwners, type FileEntry } from "@/api/gen";
import { modeBits, permFrom } from "@/components/files/files";
import { ErrorAlert } from "@/components/kit/alert";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/components/kit/dialog";
import { Field, FieldDescription, FieldGroup, FieldLabel } from "@/components/ui/field";
import { Input } from "@/components/ui/input";
import { describeError, notifySuccess } from "@/composables/feedback";
import { atNode } from "@/composables/node";
import { withSudo } from "@/composables/sudo";

type Props = {
  entries: FileEntry[];
} & { open?: boolean; onOpenChange?: (value: boolean) => void; onDone?: () => void };
export default function PermDialog({ entries, open = false, onOpenChange, onDone }: Props) {
  const { t } = useTranslation();
  const owners = useQuery({
    queryKey: ["file-owners"],
    queryFn: async () => (await getFileOwners()).data,
    staleTime: 300_000,
    enabled: open,
  });
  const [bits, updateBits] = useImmer({
    special: 0,
    owner: 6,
    group: 4,
    other: 4,
  });
  const [octal, setOctal] = useState("0644");
  const [owner, setOwner] = useState("");
  const [group, setGroup] = useState("");
  const [recursive, setRecursive] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const first = entries[0];
  const hasDir = entries.some((e) => e.type === "dir");
  const title =
    entries.length === 1
      ? first?.path
      : t("files.selected", { count: entries.length, n: entries.length });
  const [wasOpen, setWasOpen] = useState(open);
  if (wasOpen !== open) {
    setWasOpen(open);
    if (open && first) {
      const b = modeBits(first.perm);
      updateBits(b);
      setOctal(permFrom(b));
      setOwner(first.owner);
      setGroup(first.group);
      setRecursive(false);
      setError("");
    }
  }
  function onOctal(s: string) {
    if (/^0?[0-7]{3,4}$/.test(s)) {
      const b = modeBits(s.padStart(4, "0"));
      updateBits(b);
      setOctal(permFrom(b));
    } else setOctal(s);
  }
  const who = ["owner", "group", "other"] as const;
  const rights = [
    {
      bit: 4,
      key: "read",
    },
    {
      bit: 2,
      key: "write",
    },
    {
      bit: 1,
      key: "exec",
    },
  ] as const;
  function toggle(w: (typeof who)[number], bit: number, on: boolean) {
    const b = { ...bits, [w]: on ? bits[w] | bit : bits[w] & ~bit };
    updateBits(b);
    setOctal(permFrom(b));
  }
  function dirMode() {
    const b = {
      ...bits,
    };
    for (const w of who) if (b[w] & 4) b[w] |= 1;
    return permFrom(b);
  }
  async function submit() {
    if (!/^0?[0-7]{3,4}$/.test(octal)) {
      setError(t("files.perm.invalid"));
      return;
    }
    setBusy(true);
    setError("");
    const paths = entries.map((e) => e.path);
    const at = atNode();
    try {
      const modeChanged = recursive || entries.some((e) => e.perm !== octal.padStart(4, "0"));
      if (modeChanged) {
        await withSudo(() =>
          chmodFiles({
            ...at,
            body: {
              paths,
              mode: octal,
              dir_mode: recursive ? dirMode() : undefined,
              recursive: recursive,
            },
          }),
        );
      }
      const ownerChanged = recursive || entries.some((e) => e.owner !== owner || e.group !== group);
      if (ownerChanged && (owner || group)) {
        await withSudo(() =>
          chownFiles({
            ...at,
            body: {
              paths,
              owner: owner || undefined,
              group: group || undefined,
              recursive: recursive,
            },
          }),
        );
      }
      notifySuccess(t("files.perm.done"));
      onOpenChange?.(false);
      onDone?.();
    } catch (err) {
      setError(describeError(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent className="sm:max-w-[460px]">
        <DialogHeader>
          <DialogTitle>{t("files.perm.title")}</DialogTitle>
          <DialogDescription className="truncate font-mono text-xs">{title}</DialogDescription>
        </DialogHeader>
        <form
          id="perm-dialog"
          onSubmit={(e) => {
            e.preventDefault();
            void submit();
          }}
        >
          <FieldGroup>
            <div className="overflow-hidden rounded-lg border">
              <table className="w-full text-xs">
                <thead>
                  <tr className="bg-muted/40 border-b">
                    <th className="text-muted-foreground h-8 px-3 text-left text-xs font-medium" />
                    {rights.map((r) => (
                      <th
                        key={r.key}
                        className="text-muted-foreground h-8 px-2 text-center text-xs font-medium"
                      >
                        {t(`files.perm.${r.key}`)}
                      </th>
                    ))}
                  </tr>
                </thead>
                <tbody>
                  {who.map((w) => (
                    <tr key={w} className="border-b last:border-0">
                      <td className="px-3 py-2">{t(`files.perm.${w}`)}</td>
                      {rights.map((r) => (
                        <td key={r.key} className="px-2 py-2 text-center">
                          <Checkbox
                            checked={(bits[w] & r.bit) !== 0}
                            aria-label={`${t(`files.perm.${w}`)} · ${t(`files.perm.${r.key}`)}`}
                            onCheckedChange={(v) => toggle(w, r.bit, v === true)}
                          />
                        </td>
                      ))}
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>
            <Field>
              <FieldLabel htmlFor="perm-octal">{t("files.perm.octal")}</FieldLabel>
              <Input
                id="perm-octal"
                value={octal}
                maxLength={5}
                onChange={(e) => onOctal(e.target.value)}
                className="w-28 font-mono"
              />
            </Field>
            <div className="grid gap-3 sm:grid-cols-2">
              <Field>
                <FieldLabel htmlFor="perm-owner">{t("files.perm.ownerName")}</FieldLabel>
                <AccountPicker
                  id="perm-owner"
                  value={owner}
                  onValueChange={setOwner}
                  kind="user"
                  accounts={owners.data?.users ?? []}
                  label={t("files.perm.ownerName")}
                />
              </Field>
              <Field>
                <FieldLabel htmlFor="perm-group">{t("files.perm.groupName")}</FieldLabel>
                <AccountPicker
                  id="perm-group"
                  value={group}
                  onValueChange={setGroup}
                  kind="group"
                  accounts={owners.data?.groups ?? []}
                  label={t("files.perm.groupName")}
                />
              </Field>
            </div>
            {hasDir ? (
              <Field orientation="horizontal">
                <Checkbox
                  id="perm-recursive"
                  checked={recursive}
                  onCheckedChange={(v) => setRecursive(v === true)}
                />
                <div className="flex flex-col gap-0.5">
                  <FieldLabel htmlFor="perm-recursive" className="font-normal">
                    {t("files.perm.recursive")}
                  </FieldLabel>
                  <FieldDescription>{t("files.perm.recursiveHint")}</FieldDescription>
                </div>
              </Field>
            ) : null}
          </FieldGroup>
        </form>
        {error ? <ErrorAlert>{error}</ErrorAlert> : null}
        <DialogFooter>
          <FormActions form="perm-dialog" busy={busy} onCancel={() => onOpenChange?.(false)}>
            {t("common.save")}
          </FormActions>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
