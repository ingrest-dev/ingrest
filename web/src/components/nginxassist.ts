import {
  autocompletion,
  type CompletionContext,
  type CompletionResult,
} from "@codemirror/autocomplete";
import { linter, type Diagnostic } from "@codemirror/lint";
import { indentService, indentUnit } from "@codemirror/language";
import { Prec, type Extension } from "@codemirror/state";
import type { EditorView } from "@codemirror/view";
import {
  checkWebServerConfig,
  listWebServerDirectives,
  type ConfigCheckInBody,
  type DirectiveItem,
} from "@/api/gen";
import { currentNode } from "@/composables/node";

export type NginxContext = ConfigCheckInBody["context"];

const dataBlocks = new Set([
  "map",
  "geo",
  "geoip2",
  "types",
  "split_clients",
  "charset_map",
  "match",
]);

const children: Record<string, Record<string, string>> = {
  main: { events: "events", http: "http", stream: "stream", mail: "mail" },
  http: { server: "server", upstream: "upstream" },
  server: { location: "location", if: "server_if" },
  location: { location: "location", if: "location_if", limit_except: "limit_except" },
  location_if: { location: "location", if: "location_if", limit_except: "limit_except" },
  stream: { server: "stream_server", upstream: "stream_upstream" },
  mail: { server: "mail_server" },
};

let table: Promise<DirectiveItem[]> | undefined;
currentNode.subscribe(() => {
  table = undefined;
});

export function directives() {
  table ??= listWebServerDirectives().then(
    (r) => r.data.items,
    (e: unknown) => {
      table = undefined;
      throw e;
    },
  );
  return table;
}

function scan(text: string, root: string): { ctx: string; fresh: boolean; depth: number } {
  const stack = [root];
  let words: string[] = [];
  let i = 0;
  while (i < text.length) {
    const c = text[i]!;
    if (/\s/.test(c)) {
      i++;
      continue;
    }
    if (c === "#") {
      while (i < text.length && text[i] !== "\n") i++;
      if (i >= text.length) return { ctx: "", fresh: false, depth: stack.length - 1 };
      continue;
    }
    if (c === ";") {
      words = [];
      i++;
      continue;
    }
    if (c === "}") {
      if (stack.length > 1) stack.pop();
      words = [];
      i++;
      continue;
    }
    if (c === "{") {
      const name = words[0] ?? "";
      if (name.endsWith("_by_lua_block")) {
        let depth = 1;
        i++;
        while (i < text.length && depth > 0) {
          const ch = text[i]!;
          if (ch === "-" && text[i + 1] === "-") {
            const long = /^--\[(=*)\[/.exec(text.slice(i, i + 64));
            const end = long
              ? text.indexOf(`]${long[1]}]`, i + long[0].length)
              : text.indexOf("\n", i);
            i = end < 0 ? text.length : end + (long ? long[1]!.length + 2 : 1);
            continue;
          }
          const long = ch === "[" ? /^\[(=*)\[/.exec(text.slice(i, i + 64)) : null;
          if (long) {
            const end = text.indexOf(`]${long[1]}]`, i + long[0].length);
            i = end < 0 ? text.length : end + long[1]!.length + 2;
            continue;
          }
          if (ch === '"' || ch === "'") {
            i++;
            while (i < text.length && text[i] !== ch && text[i] !== "\n")
              i += text[i] === "\\" ? 2 : 1;
            i++;
            continue;
          }
          if (ch === "{") depth++;
          else if (ch === "}") depth--;
          i++;
        }
        if (depth > 0) return { ctx: "", fresh: false, depth: stack.length };
        words = [];
        continue;
      }
      const top = stack[stack.length - 1]!;
      stack.push(dataBlocks.has(name) ? "" : (children[top]?.[name] ?? ""));
      words = [];
      i++;
      continue;
    }
    let j = i;
    if (c === '"' || c === "'") {
      j++;
      while (j < text.length && text[j] !== c) j += text[j] === "\\" ? 2 : 1;
      if (j >= text.length) return { ctx: "", fresh: false, depth: stack.length - 1 };
      j++;
    } else {
      while (j < text.length && !/[\s;{]/.test(text[j]!)) j += text[j] === "\\" ? 2 : 1;
    }
    words.push(text.slice(i, j));
    i = j;
  }
  return { ctx: stack[stack.length - 1]!, fresh: words.length === 0, depth: stack.length - 1 };
}

function completion(root: NginxContext) {
  return async (cx: CompletionContext): Promise<CompletionResult | null> => {
    const word = cx.matchBefore(/[a-z_0-9]*/);
    if (!word || (word.from === word.to && !cx.explicit)) return null;
    const { ctx, fresh } = scan(cx.state.doc.sliceString(0, word.from), root);
    if (!ctx || !fresh) return null;
    const items = await directives().catch(() => []);
    const options = items.flatMap((d) => {
      const form = d.forms.find((f) => f.contexts.includes(ctx));
      return form
        ? [
            {
              label: d.name,
              type: form.block ? "class" : "keyword",
              detail: form.block ? `${form.usage} { }` : form.usage,
            },
          ]
        : [];
    });
    return { from: word.from, options, validFor: /^[a-z_0-9]*$/ };
  };
}

const encoder = new TextEncoder();

function charOffset(text: string, bytes: number) {
  let n = 0;
  for (let i = 0; i < text.length;) {
    if (n >= bytes) return i;
    const cp = text.codePointAt(i)!;
    n += encoder.encode(String.fromCodePoint(cp)).length;
    i += cp > 0xffff ? 2 : 1;
  }
  return text.length;
}

function lint(root: NginxContext) {
  return async (view: EditorView): Promise<Diagnostic[]> => {
    const text = view.state.doc.toString();
    if (!text.trim()) return [];
    const { data } = await checkWebServerConfig({ body: { text, context: root } }).catch(() => ({
      data: { issues: [] },
    }));
    const doc = view.state.doc;
    return data.issues.map((issue) => {
      const line = doc.line(Math.min(Math.max(issue.line, 1), doc.lines));
      let from = Math.min(line.from + charOffset(line.text, issue.col - 1), line.to);
      if (from === line.to && from > line.from) from--;
      const len = /^[^\s;{}]*/.exec(doc.sliceString(from, line.to))?.[0].length ?? 0;
      return {
        from,
        to: Math.min(from + Math.max(len, 1), doc.length),
        severity: issue.severity === "warning" ? ("warning" as const) : ("error" as const),
        message: issue.message,
      };
    });
  };
}

function indent(root: NginxContext) {
  return indentService.of((cx, pos) => {
    const line = cx.lineAt(pos);
    const { depth } = scan(cx.state.doc.sliceString(0, line.from), root);
    const closing = /^\s*}/.test(line.text) ? 1 : 0;
    return Math.max(depth - closing, 0) * cx.unit;
  });
}

export function nginxAssist(root: NginxContext): Extension {
  return Prec.high([
    indentUnit.of("    "),
    indent(root),
    autocompletion({ override: [completion(root)], icons: false }),
    linter(lint(root), { delay: 600 }),
  ]);
}
