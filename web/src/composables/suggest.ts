import { useState } from "react";

export type Suggestion = { value: string; label?: string; hint?: string; group?: string };
export type SearchOption = { value: string; label: string; hint?: string };

const LIMIT = 100;

export function asSuggestions(list: readonly string[]): Suggestion[] {
  return list.map((value) => ({ value }));
}

export function matchSuggestions(options: Suggestion[], query: string, limit = LIMIT) {
  const q = query.trim().toLowerCase();
  if (!q) return byGroup(options).slice(0, limit);
  const scored: { s: Suggestion; rank: number }[] = [];
  for (const s of options) {
    const label = (s.label ?? s.value).toLowerCase();
    if (label === q || s.value.toLowerCase() === q) scored.push({ s, rank: 0 });
    else if (label.startsWith(q)) scored.push({ s, rank: 1 });
    else if (`${label} ${s.value} ${s.hint ?? ""}`.toLowerCase().includes(q))
      scored.push({ s, rank: 2 });
  }
  const ranked = scored.sort((a, b) => a.rank - b.rank).map((x) => x.s);
  return byGroup(ranked).slice(0, limit);
}

function byGroup(list: Suggestion[]) {
  const groups = new Map<string | undefined, Suggestion[]>();
  for (const s of list) {
    const items = groups.get(s.group);
    if (items) items.push(s);
    else groups.set(s.group, [s]);
  }
  return [...groups.values()].flat();
}

export interface SuggestState {
  focused: boolean;
  dismissed: boolean;
  picked?: number;
}

export interface SuggestKey {
  key: string;
  preventDefault(): void;
  stopPropagation(): void;
}

export function suggestActive(state: SuggestState, count: number, first: boolean) {
  const i = state.picked;
  if (i !== undefined && i < count) return i;
  return first && count ? 0 : -1;
}

export function suggestVisible(state: SuggestState, count: number) {
  return state.focused && !state.dismissed && count > 0;
}

export function suggestKeydown(
  state: SuggestState,
  matches: Suggestion[],
  first: boolean,
  e: SuggestKey,
): { state: SuggestState; chosen?: Suggestion } {
  const n = matches.length;
  if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    if (!n) return { state };
    e.preventDefault();
    e.stopPropagation();
    if (state.dismissed) return { state: { ...state, dismissed: false, picked: undefined } };
    const active = suggestActive(state, n, first);
    const step = e.key === "ArrowDown" ? 1 : -1;
    const picked = active < 0 && step < 0 ? n - 1 : (active + step + n) % n;
    return { state: { ...state, picked } };
  }
  if (!suggestVisible(state, n)) return { state };
  const hit = matches[suggestActive(state, n, first)];
  if (e.key === "Enter" && hit) {
    e.preventDefault();
    e.stopPropagation();
    return { state: { ...state, dismissed: true, picked: undefined }, chosen: hit };
  }
  return { state };
}

export function useSuggest(
  options: Suggestion[],
  query: string,
  pick: (s: Suggestion) => void,
  first = false,
) {
  const [state, setState] = useState<SuggestState>({ focused: false, dismissed: false });
  const matches = matchSuggestions(options, query);
  const active = suggestActive(state, matches.length, first);
  const visible = suggestVisible(state, matches.length);

  function reopen() {
    setState((s) => ({ ...s, dismissed: false, picked: undefined }));
  }

  function choose(s: Suggestion) {
    pick(s);
    setState((prev) => ({ ...prev, dismissed: true, picked: undefined }));
  }

  function keydown(e: SuggestKey) {
    const next = suggestKeydown(state, matches, first, e);
    setState(next.state);
    if (next.chosen) pick(next.chosen);
  }

  return {
    focused: state.focused,
    setFocused: (focused: boolean) => setState((s) => ({ ...s, focused })),
    dismissed: state.dismissed,
    setDismissed: (dismissed: boolean) => setState((s) => ({ ...s, dismissed })),
    matches,
    active,
    visible,
    reopen,
    choose,
    keydown,
  };
}

export type Suggest = ReturnType<typeof useSuggest>;
