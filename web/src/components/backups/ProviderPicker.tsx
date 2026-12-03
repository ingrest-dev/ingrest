import { useTranslation } from "react-i18next";
import { useState } from "react";
import { Check, ChevronsUpDown, Cloud, Cloudy, HardDrive, Server } from "lucide-react";
import type { BackupStorageProvider } from "@/api/gen";
import { Badge } from "@/components/kit/badge";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/kit/command";
import { PickerButton } from "@/components/kit/picker-button";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";
import { tx } from "@/i18n";
import { Dynamic } from "@/lib/dynamic";

const groups = ["object", "server", "drive", "local"] as const;

const groupIcons = { object: Cloud, server: Server, drive: Cloudy, local: HardDrive };

export function providerHint(p: BackupStorageProvider) {
  return tx(`backups.providers.hints.${p.id}`, { defaultValue: "" });
}

export function providerLimits(p: BackupStorageProvider) {
  return tx(`backups.providers.limits.${p.id}`, { defaultValue: "" });
}

type Props = {
  id?: string;
  providers: BackupStorageProvider[];
  value: string;
  disabled?: boolean;
  onValueChange: (id: string) => void;
};
export default function ProviderPicker({ id, providers, value, disabled, onValueChange }: Props) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const current = providers.find((p) => p.id === value);
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <PickerButton
            id={id}
            role="combobox"
            aria-expanded={open}
            disabled={disabled}
            className="w-full"
          />
        }
      >
        <span className="flex min-w-0 items-center gap-2">
          {current ? (
            <Dynamic is={groupIcons[current.group]} className="text-muted-foreground" />
          ) : null}
          <span className="truncate">{current?.name ?? t("backups.providers.pick")}</span>
        </span>
        <ChevronsUpDown className="opacity-50" />
      </PopoverTrigger>
      <PopoverContent align="start" className="w-(--anchor-width) min-w-72 p-0">
        <Command>
          <CommandInput placeholder={t("backups.providers.search")} />
          <CommandList className="max-h-96">
            <CommandEmpty>{t("backups.providers.empty")}</CommandEmpty>
            {groups.map((g) => (
              <CommandGroup key={g} heading={t(`backups.providers.groups.${g}`)}>
                {providers
                  .filter((p) => p.group === g)
                  .map((p) => (
                    <CommandItem
                      key={p.id}
                      value={p.id}
                      keywords={[
                        p.name,
                        p.backend ?? "",
                        providerHint(p),
                        t(`backups.providers.groups.${g}`),
                      ]}
                      onSelect={() => {
                        onValueChange(p.id);
                        setOpen(false);
                      }}
                    >
                      <Dynamic is={groupIcons[p.group]} className="text-muted-foreground" />
                      <span className="flex min-w-0 flex-1 flex-col">
                        <span className="truncate">{p.name}</span>
                        <span className="text-muted-foreground text-xs">{providerHint(p)}</span>
                      </span>
                      <span className="flex shrink-0 gap-1">
                        {p.connect ? (
                          <Badge variant="muted">{t(`backups.providers.${p.connect}`)}</Badge>
                        ) : null}
                        {p.features.archive ? (
                          <Badge variant="muted">{t("backups.providers.archive")}</Badge>
                        ) : null}
                        {p.features.pitr ? (
                          <Badge variant="muted">{t("backups.providers.pitr")}</Badge>
                        ) : null}
                        {p.features.protection ? (
                          <Badge variant="muted">{t("backups.providers.protection")}</Badge>
                        ) : null}
                      </span>
                      {p.id === value ? <Check /> : null}
                    </CommandItem>
                  ))}
              </CommandGroup>
            ))}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
