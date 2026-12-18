import { useTranslation } from "react-i18next";
import { cn } from "@/lib/utils";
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

type DiffLine = {
  text: string;
  variant: "default" | "added" | "removed" | "highlighted";
};
type Props = {
  text: string;
  diff?: boolean;
  title?: string;
  language?: string;
  maxHeight?: string;
  empty?: string;
  lineNumbers?: boolean;
  wrap?: boolean;
  copy?: boolean;
  clickable?: boolean;
  onLineClick?: (index: number) => void;
  className?: string;
};
export default function CodeView({
  text,
  diff,
  title,
  language: languageProp,
  maxHeight = "60vh",
  empty,
  lineNumbers = true,
  wrap,
  copy = true,
  clickable,
  onLineClick,
  className,
}: Props) {
  const { t } = useTranslation();
  const byName: [RegExp, string][] = [
    [/\.ya?ml$/i, "yaml"],
    [/(^|\/)\.env$|\.env$/i, "dotenv"],
    [/\.json$|\/inspect$/i, "json"],
    [/\.(conf|angie)$/i, "nginx"],
    [/\.(service|socket|timer|container|pod|volume|network|kube|image|build)$/i, "systemd"],
    [/dockerfile$/i, "dockerfile"],
    [/\.(sh|bash)$/i, "bash"],
    [/\.sql$/i, "sql"],
  ];
  const language = languageProp ?? byName.find(([re]) => title && re.test(title))?.[1] ?? "";
  const tokens = useHighlightedCode(diff ? "" : text, language);
  const diffLines: DiffLine[] = diff
    ? text
        .replace(/\n$/, "")
        .split("\n")
        .map((l): DiffLine => {
          if (l.startsWith("+++") || l.startsWith("---") || l.startsWith("@@"))
            return {
              text: l,
              variant: "highlighted",
            };
          if (l.startsWith("+"))
            return {
              text: l.slice(1),
              variant: "added",
            };
          if (l.startsWith("-"))
            return {
              text: l.slice(1),
              variant: "removed",
            };
          return {
            text: l.startsWith(" ") ? l.slice(1) : l,
            variant: "default",
          };
        })
    : [];
  const style = { maxHeight };
  return (
    <CodeBlock className={cn("shrink-0", className)}>
      {title !== undefined ? (
        <CodeBlockHeader>
          <CodeBlockTitle className="font-mono text-xs">{title}</CodeBlockTitle>
          {text && copy && (
            <CodeBlockActions>
              <CodeBlockCopyButton value={text} />
            </CodeBlockActions>
          )}
        </CodeBlockHeader>
      ) : (
        text &&
        copy && (
          <CodeBlockActions>
            <CodeBlockCopyButton value={text} />
          </CodeBlockActions>
        )
      )}
      {!text ? (
        <p className="text-muted-foreground px-3 py-4 text-sm">{empty ?? t("common.empty")}</p>
      ) : diff ? (
        <CodeBlockContent wrap={wrap} className="text-xs" style={style}>
          {diffLines.map((l, i) => (
            <CodeBlockLine
              key={i}
              variant={l.variant}
              className={cn(l.variant === "highlighted" && "text-muted-foreground")}
            >
              {l.text}
            </CodeBlockLine>
          ))}
        </CodeBlockContent>
      ) : (
        <CodeBlockContent lineNumbers={lineNumbers} wrap={wrap} className="text-xs" style={style}>
          {tokens.map((line, i) => (
            <CodeBlockLine
              key={i}
              onClick={() => {
                if (clickable) onLineClick?.(i);
              }}
              className={cn(clickable && "hover:bg-muted cursor-pointer")}
            >
              {line.map((token, j) => (
                <CodeBlockToken key={j} token={token} />
              ))}
            </CodeBlockLine>
          ))}
        </CodeBlockContent>
      )}
    </CodeBlock>
  );
}
