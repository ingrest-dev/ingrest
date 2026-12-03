import { useEffect, useEffectEvent, useImperativeHandle, useRef, type Ref } from "react";
import { defaultKeymap, history, historyKeymap, indentWithTab } from "@codemirror/commands";
import { yaml } from "@codemirror/lang-yaml";
import {
  HighlightStyle,
  StreamLanguage,
  indentUnit,
  syntaxHighlighting,
} from "@codemirror/language";
import { css } from "@codemirror/legacy-modes/mode/css";
import { dockerFile } from "@codemirror/legacy-modes/mode/dockerfile";
import { go } from "@codemirror/legacy-modes/mode/go";
import { javascript, json, typescript } from "@codemirror/legacy-modes/mode/javascript";
import { properties } from "@codemirror/legacy-modes/mode/properties";
import { python } from "@codemirror/legacy-modes/mode/python";
import { shell } from "@codemirror/legacy-modes/mode/shell";
import { pgSQL } from "@codemirror/legacy-modes/mode/sql";
import { toml } from "@codemirror/legacy-modes/mode/toml";
import { html } from "@codemirror/legacy-modes/mode/xml";
import { highlightSelectionMatches, searchKeymap } from "@codemirror/search";
import {
  Compartment,
  EditorState,
  RangeSetBuilder,
  StateEffect,
  StateField,
} from "@codemirror/state";
import {
  Decoration,
  EditorView,
  GutterMarker,
  drawSelection,
  gutter,
  highlightActiveLine,
  keymap,
  lineNumbers,
  placeholder as placeholderExt,
} from "@codemirror/view";
import { tags } from "@lezer/highlight";
import type { EditorLanguage } from "@/components/editor";
import { log } from "@/components/logmode";
import { nginxAssist, type NginxContext } from "@/components/nginxassist";
import { nginx } from "@/components/nginxmode";
import { lineMarks, type LineMark } from "@/composables/linediff";
import { cn } from "@/lib/utils";

const streams = {
  nginx,
  shell,
  json,
  javascript,
  typescript,
  css,
  html,
  toml,
  dockerfile: dockerFile,
  python,
  ini: properties,
  sql: pgSQL,
  go,
  log,
};
const setBaseline = StateEffect.define<string | undefined>();
const baselineField = StateField.define<string | undefined>({
  create: () => undefined,
  update: (v, tr) => tr.effects.reduce((acc, e) => (e.is(setBaseline) ? e.value : acc), v),
});
class Mark extends GutterMarker {
  constructor(readonly kind: LineMark) {
    super();
  }
  eq(other: Mark) {
    return other.kind === this.kind;
  }
  toDOM() {
    const el = document.createElement("span");
    el.textContent = this.kind === "-" ? "−" : this.kind;
    el.className = `cm-mark cm-mark-${this.kind === "+" ? "add" : this.kind === "~" ? "mod" : "del"}`;
    return el;
  }
}
const markers = {
  "+": new Mark("+"),
  "~": new Mark("~"),
  "-": new Mark("-"),
};
const lineDeco = {
  "+": Decoration.line({
    class: "cm-changed-add",
  }),
  "~": Decoration.line({
    class: "cm-changed",
  }),
  "-": Decoration.line({}),
};
const marksField = StateField.define<Map<number, LineMark>>({
  create: (s) =>
    s.field(baselineField, false) === undefined
      ? new Map()
      : lineMarks(s.field(baselineField)!, s.doc.toString()),
  update(v, tr) {
    if (!tr.docChanged && !tr.effects.some((e) => e.is(setBaseline))) return v;
    const base = tr.state.field(baselineField);
    return base === undefined ? new Map() : lineMarks(base, tr.state.doc.toString());
  },
  provide: (f) =>
    EditorView.decorations.compute([f], (s) => {
      const b = new RangeSetBuilder<Decoration>();
      const marks = s.field(f);
      for (const n of [...marks.keys()].sort((x, y) => x - y)) {
        if (n > s.doc.lines) continue;
        const kind = marks.get(n)!;
        if (kind !== "-") b.add(s.doc.line(n).from, s.doc.line(n).from, lineDeco[kind]);
      }
      return b.finish();
    }),
});
const changeGutter = gutter({
  class: "cm-change-gutter",
  lineMarker(v, line) {
    const n = v.state.doc.lineAt(line.from).number;
    const kind = v.state.field(marksField).get(n);
    return kind ? markers[kind] : null;
  },
  initialSpacer: () => markers["~"],
  lineMarkerChange: (u) =>
    u.docChanged || u.transactions.some((t) => t.effects.some((e) => e.is(setBaseline))),
});
const highlight = HighlightStyle.define([
  {
    tag: [
      tags.keyword,
      tags.operatorKeyword,
      tags.controlKeyword,
      tags.definitionKeyword,
      tags.modifier,
      tags.operator,
    ],
    color: "var(--syn-keyword)",
  },
  {
    tag: [tags.string, tags.special(tags.string), tags.regexp, tags.character],
    color: "var(--syn-string)",
  },
  {
    tag: [tags.number, tags.bool, tags.null, tags.atom, tags.attributeName, tags.unit],
    color: "var(--syn-constant)",
  },
  {
    tag: [tags.comment, tags.lineComment, tags.blockComment, tags.meta, tags.processingInstruction],
    color: "var(--syn-comment)",
  },
  {
    tag: [tags.comment, tags.lineComment, tags.blockComment],
    fontStyle: "italic",
  },
  {
    tag: [tags.propertyName, tags.definition(tags.propertyName), tags.tagName, tags.labelName],
    color: "var(--syn-tag)",
  },
  {
    tag: [
      tags.function(tags.variableName),
      tags.function(tags.propertyName),
      tags.definition(tags.variableName),
      tags.className,
    ],
    color: "var(--syn-function)",
  },
  {
    tag: [tags.typeName, tags.special(tags.variableName), tags.variableName, tags.self],
    color: "var(--syn-variable)",
  },
  {
    tag: [tags.punctuation, tags.separator, tags.squareBracket, tags.brace, tags.paren],
    color: "var(--muted-foreground)",
  },
  {
    tag: tags.link,
    color: "var(--syn-string)",
    textDecoration: "underline",
  },
  {
    tag: tags.invalid,
    color: "var(--syn-keyword)",
    fontWeight: "600",
  },
  {
    tag: tags.heading,
    color: "var(--syn-constant)",
    fontWeight: "600",
  },
]);
const theme = EditorView.theme({
  "&": {
    fontSize: "13px",
    backgroundColor: "transparent",
    color: "var(--foreground)",
    height: "100%",
  },
  "&.cm-focused": {
    outline: "none",
  },
  ".cm-scroller": {
    fontFamily: "var(--font-mono)",
    lineHeight: "21px",
    overflow: "auto",
  },
  ".cm-content": {
    padding: "10px 0",
    caretColor: "var(--foreground)",
  },
  ".cm-line": {
    padding: "0 16px 0 6px",
  },
  ".cm-gutters": {
    backgroundColor: "var(--card)",
    border: "none",
    color: "var(--faint)",
  },
  ".cm-lineNumbers .cm-gutterElement": {
    padding: "0 4px 0 16px",
    minWidth: "40px",
    fontSize: "12px",
  },
  ".cm-change-gutter .cm-gutterElement": {
    width: "14px",
    textAlign: "center",
    fontSize: "12px",
  },
  ".cm-mark-mod": {
    color: "var(--warning)",
  },
  ".cm-mark-add": {
    color: "var(--success)",
  },
  ".cm-mark-del": {
    color: "var(--destructive)",
  },
  ".cm-changed": {
    backgroundColor: "var(--warning-bg)",
  },
  ".cm-changed-add": {
    backgroundColor: "color-mix(in oklab, var(--success) 8%, transparent)",
  },
  ".cm-activeLine": {
    backgroundColor: "transparent",
  },
  "&.cm-focused .cm-activeLine": {
    backgroundColor: "color-mix(in oklab, var(--accent) 60%, transparent)",
  },
  "&.cm-focused .cm-activeLine.cm-changed": {
    backgroundColor: "var(--warning-bg)",
  },
  ".cm-activeLine.cm-changed": {
    backgroundColor: "var(--warning-bg)",
  },
  ".cm-activeLine.cm-changed-add": {
    backgroundColor: "color-mix(in oklab, var(--success) 8%, transparent)",
  },
  ".cm-selectionBackground, &.cm-focused .cm-selectionBackground, ::selection": {
    backgroundColor: "color-mix(in oklab, var(--info) 22%, transparent)",
  },
  ".cm-cursor": {
    borderLeftColor: "var(--foreground)",
  },
  ".cm-placeholder": {
    color: "var(--faint)",
  },
  ".cm-searchMatch": {
    backgroundColor: "color-mix(in oklab, var(--warning) 30%, transparent)",
  },
  ".cm-panels": {
    backgroundColor: "var(--muted)",
    color: "var(--foreground)",
    borderColor: "var(--border)",
  },
  ".cm-tooltip": {
    backgroundColor: "var(--popover)",
    color: "var(--popover-foreground)",
    border: "1px solid var(--border)",
    borderRadius: "8px",
    overflow: "hidden",
  },
  ".cm-tooltip-autocomplete > ul": {
    fontFamily: "var(--font-mono)",
    fontSize: "12px",
    maxHeight: "16rem",
  },
  ".cm-tooltip-autocomplete > ul > li": {
    padding: "2px 10px !important",
    lineHeight: "20px",
  },
  ".cm-tooltip-autocomplete > ul > li[aria-selected]": {
    backgroundColor: "var(--accent)",
    color: "var(--accent-foreground)",
  },
  ".cm-completionDetail": {
    color: "var(--muted-foreground)",
    fontStyle: "normal",
    marginLeft: "12px",
    fontFamily: "var(--font-sans)",
  },
  ".cm-completionMatchedText": {
    textDecoration: "none",
    fontWeight: "600",
  },
  ".cm-diagnostic": {
    padding: "6px 10px",
    fontSize: "12px",
    borderLeft: "none",
  },
  ".cm-diagnostic-error": {
    borderLeft: "3px solid var(--destructive)",
  },
  ".cm-lintRange-error": {
    backgroundImage: "none",
    textDecoration: "underline wavy var(--destructive)",
    textUnderlineOffset: "3px",
  },
});
function languageExt(lang: EditorLanguage) {
  if (lang === "yaml") return yaml();
  if (lang in streams) return StreamLanguage.define(streams[lang as keyof typeof streams]);
  return [];
}

function languageExts(lang: EditorLanguage, nginxContext?: NginxContext) {
  return [languageExt(lang), lang === "nginx" && nginxContext ? nginxAssist(nginxContext) : []];
}

function editableExts(readonly: boolean) {
  return [EditorState.readOnly.of(readonly), EditorView.editable.of(!readonly)];
}

interface CodeEditorHandle {
  focus: () => void;
}

type Props = {
  value: string;
  baseline?: string;
  language?: EditorLanguage;
  readonly?: boolean;
  placeholder?: string;
  label?: string;
  nginxContext?: NginxContext;
  onValueChange?: (value: string) => void;
  ref?: Ref<CodeEditorHandle>;
  className?: string;
};

export default function CodeEditor({
  value,
  baseline,
  language = "yaml",
  readonly = false,
  placeholder = "",
  label,
  nginxContext,
  onValueChange,
  ref,
  className,
}: Props) {
  const host = useRef<HTMLDivElement>(null);
  const view = useRef<EditorView | null>(null);
  const compartments = useRef({ language: new Compartment(), editable: new Compartment() });
  const changed = useEffectEvent((v: string) => onValueChange?.(v));
  const initial = useEffectEvent(() => ({
    value,
    baseline,
    language,
    nginxContext,
    readonly,
    placeholder,
    label,
  }));

  useEffect(() => {
    const init = initial();
    const c = compartments.current;
    const v = new EditorView({
      parent: host.current!,
      state: EditorState.create({
        doc: init.value,
        extensions: [
          lineNumbers(),
          changeGutter,
          history(),
          drawSelection(),
          highlightActiveLine(),
          highlightSelectionMatches(),
          indentUnit.of("  "),
          EditorState.tabSize.of(2),
          keymap.of([...defaultKeymap, ...historyKeymap, ...searchKeymap, indentWithTab]),
          c.language.of(languageExts(init.language, init.nginxContext)),
          syntaxHighlighting(highlight),
          theme,
          baselineField.init(() => init.baseline),
          marksField,
          c.editable.of(editableExts(init.readonly)),
          placeholderExt(init.placeholder),
          EditorView.contentAttributes.of(init.label ? { "aria-label": init.label } : {}),
          EditorView.updateListener.of((u) => {
            if (u.docChanged) changed(u.state.doc.toString());
          }),
        ],
      }),
    });
    view.current = v;
    return () => {
      v.destroy();
      view.current = null;
    };
  }, []);

  useEffect(() => {
    const v = view.current;
    if (v && value !== v.state.doc.toString())
      v.dispatch({ changes: { from: 0, to: v.state.doc.length, insert: value } });
  }, [value]);

  useEffect(() => {
    const v = view.current;
    if (v && v.state.field(baselineField) !== baseline)
      v.dispatch({ effects: setBaseline.of(baseline) });
  }, [baseline]);

  useEffect(() => {
    view.current?.dispatch({
      effects: compartments.current.editable.reconfigure(editableExts(readonly)),
    });
  }, [readonly]);

  useEffect(() => {
    view.current?.dispatch({
      effects: compartments.current.language.reconfigure(languageExts(language, nginxContext)),
    });
  }, [language, nginxContext]);

  useImperativeHandle(ref, () => ({ focus: () => view.current?.focus() }), []);

  return <div ref={host} className={cn("h-full min-h-0", className)} />;
}
