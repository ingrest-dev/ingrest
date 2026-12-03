import { expect, test } from "vite-plus/test";
import en from "./en";
import ru from "./ru";

const configurable = [
  "sudo.hint",
  "sudo.passwordHint",
  "sudo.passkeyHint",
  "sudo.passkeyOrCodeHint",
  "settings.security.sudoHint",
  "vulns.schedule.hint",
  "vulns.emptyHint",
  "outbound.workloadSheet.subtitle",
];

function lookup(tree: object, key: string): unknown {
  return key.split(".").reduce<unknown>((v, k) => (v as Record<string, unknown>)?.[k], tree);
}

test("texts about configurable values take the value, never a number", () => {
  for (const [name, bundle] of Object.entries({ en, ru }))
    for (const key of configurable) {
      const text = lookup(bundle, key);
      expect(typeof text, `${name} ${key}`).toBe("string");
      expect(text, `${name} ${key}`).toContain("{{d}}");
      expect(String(text).replace(/\d+([.,]\d+)?\s*(GB|ГБ)/g, ""), `${name} ${key}`).not.toMatch(
        /\d/,
      );
    }
});
