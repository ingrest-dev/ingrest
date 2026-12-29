import VisibleText from "@/components/VisibleText";
import { formatSize } from "@/components/files/files";

const SHORT = 200;

function rowsOf(args: unknown) {
  return Object.entries(args ?? {})
    .map(([name, value]: [string, unknown]) => {
      const text = typeof value === "string" ? value : JSON.stringify(value, null, 2);
      return { name, text, long: text.length > SHORT || text.includes("\n") };
    })
    .toSorted(
      (a, b) => Number(a.long) - Number(b.long) || (a.long ? a.text.length - b.text.length : 0),
    );
}

export default function McpArguments({ args }: { args: unknown }) {
  const rows = rowsOf(args);
  if (!rows.length) return null;
  return (
    <dl className="bg-muted/50 flex flex-col gap-1 rounded-md border px-2 py-1 font-mono text-xs">
      {rows.map(({ name, text, long }) => (
        <div key={name} className={long ? "flex flex-col gap-0.5" : "flex flex-wrap gap-x-2"}>
          <dt className="text-muted-foreground break-all">
            <VisibleText text={name} />
            {long ? ` · ${formatSize(new Blob([text]).size)}` : null}
          </dt>
          <dd
            className={
              long
                ? "bg-background max-h-64 overflow-auto rounded-sm border px-1.5 py-1 break-all whitespace-pre-wrap"
                : "min-w-0 break-all whitespace-pre-wrap"
            }
          >
            <VisibleText text={text} />
          </dd>
        </div>
      ))}
    </dl>
  );
}
