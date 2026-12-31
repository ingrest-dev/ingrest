const HIDDEN = /[\p{C}\p{Zl}\p{Zp}\p{Default_Ignorable_Code_Point}]|(?! )\p{Zs}/u;
const SPLIT = new RegExp(`(${HIDDEN.source})`, "u");

function codeOf(c: string) {
  return `U+${c.codePointAt(0)!.toString(16).toUpperCase().padStart(4, "0")}`;
}

export default function VisibleText({ text }: { text: string }) {
  return text.split(SPLIT).map((part, i) =>
    HIDDEN.test(part) && part !== "\n" && part !== "\t" ? (
      <span key={i} className="bg-warning-bg text-warning-fg rounded-sm px-0.5">
        {codeOf(part)}
      </span>
    ) : (
      part
    ),
  );
}
