import { useTranslation } from "react-i18next";
import { PickerButton } from "@/components/kit/picker-button";
import { useState, type ComponentProps } from "react";
import { Check, ChevronsUpDown } from "lucide-react";
import type { FileAccount } from "@/api/gen";
import {
  Command,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
  CommandSeparator,
} from "@/components/kit/command";
import { Popover, PopoverContent, PopoverTrigger } from "@/components/ui/popover";

type Props = {
  accounts: FileAccount[];
  current?: {
    name: string;
    id: number;
  };
  kind: "user" | "group";
  label?: string;
  value: string;
  onValueChange?: (value: string) => void;
} & Omit<ComponentProps<typeof PickerButton>, "value">;
export default function AccountPicker({
  accounts,
  current,
  kind,
  label,
  value: model,
  onValueChange,
  ...attrs
}: Props) {
  const { t } = useTranslation();
  const [open, setOpen] = useState(false);
  const [showSystem, setShowSystem] = useState(false);
  const [search, setSearch] = useState("");
  const byName = new Map(accounts.map((a) => [a.name, a]));
  const list = (() => {
    const keep = new Set([model, current?.name]);
    return accounts.filter((a) => showSystem || !a.system || keep.has(a.name));
  })();
  const hidden = accounts.filter((a) => a.system).length;
  const numeric = /^\d{1,10}$/.test(search.trim()) ? search.trim() : "";
  function idOf(name: string) {
    const a = byName.get(name);
    if (a) return a.id;
    if (current?.name === name) return current.id;
    return undefined;
  }
  const shown = (() => {
    const id = idOf(model);
    return id === undefined ? model : `${model} (${id})`;
  })();
  function pick(v: string) {
    onValueChange?.(v);
    setOpen(false);
    setSearch("");
  }
  function toggleSystem() {
    const kept = search;
    setShowSystem(!showSystem);
    queueMicrotask(() => setSearch(kept));
  }
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <PickerButton
            {...attrs}
            mono
            role="combobox"
            aria-label={label}
            aria-expanded={open}
            className="w-full"
          />
        }
      >
        <span className="truncate">{shown || "—"}</span>
        <ChevronsUpDown className="opacity-50" />
      </PopoverTrigger>
      <PopoverContent align="start" className="w-(--anchor-width) min-w-64 p-0">
        <Command>
          <CommandInput
            placeholder={t(`files.accounts.search.${kind}`)}
            value={search}
            onValueChange={setSearch}
          />
          <CommandList>
            <CommandEmpty>{t("files.accounts.empty")}</CommandEmpty>
            <CommandGroup>
              {list.map((a) => (
                <CommandItem
                  key={a.name}
                  value={`${a.name} ${a.id}`}
                  onSelect={() => {
                    pick(a.name);
                  }}
                >
                  <span className="font-mono text-xs">{a.name}</span>
                  <span className="text-muted-foreground font-mono text-xs">{a.id}</span>
                  {a.name === model ? <Check className="ml-auto" /> : null}
                </CommandItem>
              ))}
              {numeric && !accounts.some((a) => String(a.id) === numeric) ? (
                <CommandItem
                  value={numeric}
                  onSelect={() => {
                    pick(numeric);
                  }}
                >
                  <span className="text-xs">
                    {t(`files.accounts.useId.${kind}`, {
                      id: numeric,
                    })}
                  </span>
                </CommandItem>
              ) : null}
            </CommandGroup>
            {hidden ? (
              <>
                <CommandSeparator />
                <CommandGroup>
                  <CommandItem value={`${search} __system`} onSelect={toggleSystem}>
                    <span className="text-muted-foreground text-xs">
                      {showSystem
                        ? t("files.accounts.hideSystem")
                        : t("files.accounts.showSystem", { n: hidden })}
                    </span>
                  </CommandItem>
                </CommandGroup>
              </>
            ) : null}
          </CommandList>
        </Command>
      </PopoverContent>
    </Popover>
  );
}
