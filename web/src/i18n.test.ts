import { expect, test } from "vite-plus/test";
import en from "./locales/en";
import ru from "./locales/ru";

const plural = /_(zero|one|two|few|many|other)$/;

function keys(tree: object, prefix = ""): string[] {
  return Object.entries(tree).flatMap(([k, v]) =>
    v && typeof v === "object" ? keys(v, `${prefix}${k}.`) : [`${prefix}${k}`.replace(plural, "")],
  );
}

test("every locale has every key, so no locale needs a fallback", () => {
  const all = new Set(keys(en));
  for (const [name, bundle] of Object.entries({ ru })) {
    const own = new Set(keys(bundle));
    expect(
      [...all].filter((k) => !own.has(k)),
      name,
    ).toEqual([]);
  }
});
