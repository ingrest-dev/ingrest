import { expect, test } from "vite-plus/test";
import {
  asSuggestions,
  matchSuggestions,
  suggestActive,
  suggestKeydown,
  suggestVisible,
  type SuggestState,
  type Suggestion,
} from "./suggest";

const countries = [
  { value: "@country:NZ", label: "New Zealand", hint: "NZ" },
  { value: "@country:FI", label: "Finland", hint: "FI" },
  { value: "@country:DE", label: "Germany", hint: "DE" },
  { value: "@country:FJ", label: "Fiji", hint: "FJ" },
];

function key(name: string) {
  const event = {
    key: name,
    defaultPrevented: false,
    preventDefault: () => (event.defaultPrevented = true),
    stopPropagation: () => {},
  };
  return event;
}

function harness(
  options: Suggestion[],
  query: { value: string },
  pick: (s: Suggestion) => void,
  first: () => boolean = () => false,
) {
  let state: SuggestState = { focused: false, dismissed: false };
  const matches = () => matchSuggestions(options, query.value);
  return {
    focus: () => (state = { ...state, focused: true }),
    dismiss: () => (state = { ...state, dismissed: true }),
    reopen: () => (state = { ...state, dismissed: false, picked: undefined }),
    active: () => suggestActive(state, matches().length, first()),
    visible: () => suggestVisible(state, matches().length),
    keydown(e: ReturnType<typeof key>) {
      const next = suggestKeydown(state, matches(), first(), e);
      state = next.state;
      if (next.chosen) pick(next.chosen);
    },
  };
}

test("matches name, value and hint, the best match first", () => {
  expect(matchSuggestions(countries, "fi").map((s) => s.label)).toEqual(["Finland", "Fiji"]);
  expect(matchSuggestions(countries, "NEW ZEA").map((s) => s.label)).toEqual(["New Zealand"]);
  expect(matchSuggestions(countries, "de").map((s) => s.label)).toEqual(["Germany"]);
  expect(matchSuggestions(countries, "  ")).toHaveLength(4);
  expect(matchSuggestions(countries, "10.0.0.1")).toEqual([]);
  expect(matchSuggestions(asSuggestions(["main", "domain"]), "main").map((s) => s.value)).toEqual([
    "main",
    "domain",
  ]);
  expect(matchSuggestions(countries, "", 2)).toHaveLength(2);
});

test("a free value keeps Enter for the form", () => {
  const query = { value: "" };
  const out: string[] = [];
  const s = harness(countries, query, (x) => out.push(x.value));
  s.focus();
  expect(s.visible()).toBe(true);
  expect(s.active()).toBe(-1);
  const enter = key("Enter");
  s.keydown(enter);
  expect(enter.defaultPrevented).toBe(false);
  expect(out).toEqual([]);

  s.keydown(key("ArrowDown"));
  expect(s.active()).toBe(0);
  s.keydown(key("ArrowUp"));
  expect(s.active()).toBe(3);
  s.keydown(key("ArrowDown"));
  s.keydown(key("Enter"));
  expect(out).toEqual(["@country:NZ"]);
  expect(s.visible()).toBe(false);
});

test("tags take the first match, an address takes nothing", () => {
  const query = { value: "fi" };
  const out: string[] = [];
  const s = harness(
    countries,
    query,
    (x) => out.push(x.value),
    () => !!query.value,
  );
  s.focus();
  expect(s.active()).toBe(0);
  s.keydown(key("Enter"));
  expect(out).toEqual(["@country:FI"]);

  s.reopen();
  query.value = "10.0.0.1";
  expect(s.active()).toBe(-1);
  expect(s.visible()).toBe(false);
  const enter = key("Enter");
  s.keydown(enter);
  expect(enter.defaultPrevented).toBe(false);
  expect(out).toHaveLength(1);
});

test("a shorter list drops a stale choice, a dismissed list comes back by arrow", () => {
  const query = { value: "" };
  const s = harness(countries, query, () => {});
  s.focus();
  s.keydown(key("ArrowUp"));
  expect(s.active()).toBe(3);
  query.value = "fi";
  expect(s.active()).toBe(-1);
  s.dismiss();
  expect(s.visible()).toBe(false);
  s.keydown(key("ArrowDown"));
  expect(s.visible()).toBe(true);
});

test("groups stay together, the group of the best match comes first", () => {
  const mixed = [
    { value: "a", label: "Fresh", group: "Lists" },
    { value: "b", label: "Afro", group: "Lists" },
    { value: "c", label: "France", group: "Countries" },
    { value: "d", label: "Africa", group: "Countries" },
  ];
  expect(matchSuggestions(mixed, "fr").map((s) => s.label)).toEqual([
    "Fresh",
    "Afro",
    "France",
    "Africa",
  ]);

  const options = [
    { value: "@list:a", label: "Office", group: "Lists" },
    { value: "@list:b", label: "Finance", group: "Lists" },
    { value: "@country:FR", label: "France", group: "Countries" },
    { value: "@country:FI", label: "Fi", group: "Countries" },
    { value: "@list:c", label: "Fin list", group: "Lists" },
  ];
  expect(matchSuggestions(options, "").map((s) => s.value)).toEqual([
    "@list:a",
    "@list:b",
    "@list:c",
    "@country:FR",
    "@country:FI",
  ]);
  expect(matchSuggestions(options, "fi").map((s) => s.label)).toEqual([
    "Fi",
    "Finance",
    "Fin list",
    "Office",
  ]);
});
