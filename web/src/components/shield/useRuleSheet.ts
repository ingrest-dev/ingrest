import { useState } from "react";
import type { ShieldRuleItem } from "@/api/gen";
import { useRoute, useRouter } from "@/lib/nav";

function ruleFromQuery(
  id: string | undefined,
  rules: ShieldRuleItem[] | undefined,
): ShieldRuleItem | undefined {
  return id ? rules?.find((r) => r.id === id) : undefined;
}

export function useRuleSheet(rules: ShieldRuleItem[] | undefined) {
  const route = useRoute();
  const router = useRouter();
  const ruleKey = route.query.rule;
  const [open, setOpenState] = useState(() => !!ruleFromQuery(ruleKey, rules));
  const [editing, setEditing] = useState<ShieldRuleItem | null>(
    () => ruleFromQuery(ruleKey, rules) ?? null,
  );
  const [seen, setSeen] = useState({ ruleKey, rules });

  if (seen.ruleKey !== ruleKey || seen.rules !== rules) {
    setSeen({ ruleKey, rules });
    const rule = open ? undefined : ruleFromQuery(ruleKey, rules);
    if (rule) {
      setEditing(rule);
      setOpenState(true);
    }
  }

  function setKey(id?: string) {
    void router.patch({ rule: id || undefined });
  }

  function setOpen(v: boolean) {
    setOpenState(v);
    if (!v && route.query.rule) setKey();
  }

  function show(rule: ShieldRuleItem | null) {
    setEditing(rule);
    setOpenState(true);
    if (rule) setKey(rule.id);
  }

  return { open, setOpen, editing, show };
}
