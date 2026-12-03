import { useEffect, useMemo, useRef, useState } from "react";
import type { GrammarState } from "shiki/core";

import { loadHighlighter, type HighlightedToken, type Highlighter } from "./highlighter";

interface Done {
  highlighter: Highlighter | null;
  text: string;
  lines: HighlightedToken[][];
  state?: GrammarState;
}

export function useHighlightedCode(value: string, language: string) {
  const [loaded, setLoaded] = useState<{
    language: string;
    highlighter: Highlighter | null;
  } | null>(null);
  const done = useRef<Done>({ highlighter: null, text: "", lines: [] });

  useEffect(() => {
    let cancelled = false;
    loadHighlighter(language)
      .then((next) => {
        if (!cancelled) setLoaded({ language, highlighter: next });
      })
      .catch(() => {});
    return () => {
      cancelled = true;
    };
  }, [language]);

  const current = loaded?.language === language ? loaded.highlighter : null;

  return useMemo<HighlightedToken[][]>(() => {
    const code = value.endsWith("\n") ? value.slice(0, -1) : value;

    if (!current) return code.split("\n").map((line) => (line ? [{ content: line }] : []));

    let cache = done.current;
    if (cache.highlighter !== current || !code.startsWith(cache.text))
      cache = { highlighter: current, text: "", lines: [] };

    const end = code.lastIndexOf("\n") + 1;

    if (end > cache.text.length) {
      const result = current.highlight(code.slice(cache.text.length, end - 1), cache.state);
      cache = {
        highlighter: current,
        text: code.slice(0, end),
        lines: [...cache.lines, ...result.lines],
        state: result.state,
      };
    }
    done.current = cache;

    const tail = current.highlight(code.slice(end), cache.state).lines[0] ?? [];

    return [...cache.lines, tail];
  }, [value, current]);
}
