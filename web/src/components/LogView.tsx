import { nextTick } from "@/lib/hooks";
import { useTranslation } from "react-i18next";
import { useRef, useState, useEffect, useEffectEvent } from "react";
import { cn } from "@/lib/utils";
import { ArrowDown } from "lucide-react";
import type { LogLine } from "@/api/gen";
import { Button } from "@/components/ui/button";
import { formatDateTime, formatTime, wallClock } from "@/composables/datetime";
import {
  CodeBlock,
  CodeBlockActions,
  CodeBlockContent,
  CodeBlockCopyButton,
  CodeBlockHeader,
  CodeBlockLine,
  CodeBlockTitle,
  CodeBlockToken,
  useHighlightedCode,
} from "@/components/kit/code-block";

type Props = {
  lines: (LogLine & {
    level?: string;
  })[];
  title?: string;
  maxHeight?: string;
  empty?: string;
  dated?: boolean;
  serverTime?: boolean;
  className?: string;
};
export default function LogView({
  lines,
  title,
  maxHeight = "50vh",
  empty,
  dated,
  serverTime,
  className,
}: Props) {
  const { t } = useTranslation();
  const content = useRef<HTMLPreElement | null>(null);
  const [follow, setFollow] = useState(true);
  const text = lines.map((l) => l.line).join("\n");
  const tokens = useHighlightedCode(text, "ansi");
  function onScroll() {
    const e = content.current;
    if (e) setFollow(e.scrollHeight - e.scrollTop - e.clientHeight < 24);
  }
  async function toBottom() {
    await nextTick();
    const e = content.current;
    if (e) e.scrollTop = e.scrollHeight;
    setFollow(true);
  }
  const lastSeq = lines.at(-1)?.seq;
  const onLines = useEffectEvent(() => {
    if (follow) void toBottom();
  });
  useEffect(() => {
    onLines();
  }, [lastSeq]);
  function time(raw: string) {
    const at = serverTime ? wallClock(new Date(raw)) : raw;
    return dated
      ? formatDateTime(at, {
          seconds: true,
        })
      : formatTime(at, {
          seconds: true,
        });
  }
  function tone(l: { line: string; level?: string }) {
    if (l.level ? l.level === "error" : /\b(error|failed|fatal)\b/i.test(l.line))
      return "text-destructive";
    if (l.level ? l.level === "warn" : /\bwarn(ing)?\b/i.test(l.line)) return "text-warning-fg";
    return "";
  }
  return (
    <CodeBlock className={cn("relative", className)}>
      {title !== undefined && (
        <CodeBlockHeader>
          <CodeBlockTitle>{title}</CodeBlockTitle>
          {lines.length > 0 && (
            <CodeBlockActions>
              <CodeBlockCopyButton value={text} />
            </CodeBlockActions>
          )}
        </CodeBlockHeader>
      )}
      {!lines.length ? (
        <p className="text-muted-foreground px-3 py-3 text-sm">{empty ?? t("jobs.noLog")}</p>
      ) : (
        <CodeBlockContent
          ref={content}
          onScroll={onScroll}
          className="text-xs"
          style={{ maxHeight }}
        >
          {lines.map((l, i) => (
            <CodeBlockLine key={l.seq} className={cn(tone(l))}>
              <span className="text-muted-foreground pr-3 select-none">{time(l.at)}</span>
              {tone(l)
                ? l.line
                : (tokens[i] ?? []).map((token, j) => <CodeBlockToken key={j} token={token} />)}
            </CodeBlockLine>
          ))}
        </CodeBlockContent>
      )}
      {!follow && (
        <Button
          size="icon"
          variant="secondary"
          title={t("jobs.follow")}
          onClick={() => void toBottom()}
          className="absolute right-3 bottom-3"
        >
          <ArrowDown className="size-3.5" />
        </Button>
      )}
    </CodeBlock>
  );
}
