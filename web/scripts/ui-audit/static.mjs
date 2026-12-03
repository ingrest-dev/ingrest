import process from "node:process";
import console from "node:console";
import { readFileSync, readdirSync, statSync, writeFileSync, mkdirSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";

const web = join(dirname(fileURLToPath(import.meta.url)), "../..");
const require = createRequire(join(web, "package.json"));
const { parseSync, traverse } = require("@babel/core");
const src = join(web, "src");
const out = process.argv[2] ?? join(web, "../docs.local/ui-audit");
const skip = ["components/ui", "api/gen", "locales"];
const fields = new Set([
  "Input",
  "Textarea",
  "Select",
  "SelectTrigger",
  "Switch",
  "Checkbox",
  "SegmentedControl",
  "RadioGroup",
  "Combobox",
  "TagsInput",
  "PasswordInput",
  "SearchSelect",
  "SuggestInput",
  "CodeEditor",
  "DirPicker",
  "Slider",
  "ToggleGroup",
]);
const sections = new Set([
  "FormSection",
  "FieldSet",
  "FieldLegend",
  "Tabs",
  "TabsList",
  "SideTabs",
  "Separator",
  "FieldSeparator",
]);
const rows = new Set([
  "TableCell",
  "TableRow",
  "TableHead",
  "Item",
  "ItemActions",
  "ItemContent",
  "li",
  "EmptyRow",
  "CommandItem",
  "DropdownMenuItem",
]);
const nameOf = (n) =>
  n.type === "JSXIdentifier"
    ? n.name
    : n.type === "JSXMemberExpression"
      ? `${nameOf(n.object)}.${n.property.name}`
      : "";
const attr = (el, name) =>
  el.attributes.find((a) => a.type === "JSXAttribute" && a.name.name === name);
const classOf = (el) => {
  const a = attr(el, "className");
  if (!a?.value) return "";
  if (a.value.type === "StringLiteral") return a.value.value;
  return (
    JSON.stringify(a.value)
      .match(/"value":"([^"]*)"/g)
      ?.map((m) => m.slice(9, -1))
      .join(" ") ?? ""
  );
};

function walk(dir, list = []) {
  for (const entry of readdirSync(dir)) {
    const path = join(dir, entry);
    if (statSync(path).isDirectory()) {
      if (!skip.some((s) => path.endsWith(s))) walk(path, list);
    } else if (path.endsWith(".tsx") && !path.endsWith(".test.tsx")) list.push(path);
  }
  return list;
}

const findings = [];
for (const file of walk(src)) {
  const rel = relative(src, file);
  const text = readFileSync(file, "utf8");
  const ast = parseSync(text, {
    configFile: false,
    babelrc: false,
    filename: file,
    parserOpts: { plugins: ["typescript", "jsx"] },
  });
  const add = (rule, line, detail) => findings.push({ file: `web/src/${rel}`, line, rule, detail });
  const opened = [];
  traverse(ast, {
    JSXElement(path) {
      const el = path.node.openingElement;
      const tag = nameOf(el.name);
      const line = el.loc.start.line;
      const cls = classOf(el);
      if (tag === "DialogContent" || tag === "SheetContent") {
        const counts = { fields: 0, sections: 0, tabs: false, nested: [] };
        path.traverse({
          JSXOpeningElement(inner) {
            const name = nameOf(inner.node.name);
            if (fields.has(name)) counts.fields++;
            if (sections.has(name)) counts.sections++;
            if (/Tabs/.test(name)) counts.tabs = true;
            if (
              /(Sheet|Dialog)$/.test(name) &&
              !/^(Confirm|Sudo|Alert)/.test(name) &&
              !/^(Sheet|Dialog)$/.test(name)
            )
              counts.nested.push(name);
            if (name === "Sheet" || name === "Dialog") counts.nested.push(name);
          },
        });
        const kind = tag === "DialogContent" ? "Dialog" : "Sheet";
        opened.push(kind);
        if (kind === "Dialog" && (counts.fields > 4 || counts.sections > 0 || counts.tabs))
          add(
            "dialog-should-be-sheet",
            line,
            `${counts.fields} fields, ${counts.sections} sections${counts.tabs ? ", tabs" : ""}`,
          );
        if (counts.nested.length)
          add(
            "nested-overlay",
            line,
            `${kind} renders ${[...new Set(counts.nested)].join(", ")} inside`,
          );
        if (kind === "Sheet" && /(^| )(sm:|md:|lg:)?(max-w-|w-\[|min-w-)/.test(cls))
          add(
            "overlay-width-class",
            line,
            `${kind} width via className "${cls.match(/\S*(max-w-|w-\[|min-w-)\S*/g)?.join(" ")}"`,
          );
      }
      if (/^Table(Cell|Head)$/.test(tag)) {
        const pad = cls
          .match(/(^| )(p[lrx]?-\S+)/g)
          ?.map((s) => s.trim())
          .filter(
            (s) =>
              !/^(pl-4|pr-4|p-0|pr-0|pr-3|pl-3\.5)$/.test(s) &&
              !(s === "px-4" && attr(el, "colSpan")),
          );
        if (pad?.length) add("table-cell-padding", line, `${tag} ${pad.join(" ")}`);
      }
      if (tag === "TableRow" && /border-/.test(cls))
        add("table-row-border", line, cls.match(/\S*border-\S*/g).join(" "));
      if (/(^| )text-\[\d/.test(cls) || /(^| )text-(2xs|xxs)/.test(cls))
        add("off-scale-text", line, cls.match(/\S*text-\[\S*|\S*text-2xs\S*/g)?.join(" ") ?? "");
      if (
        /(^| )(text|bg|border)-(red|green|blue|yellow|orange|amber|emerald|sky|rose|gray|zinc|slate|neutral)-\d/.test(
          cls,
        )
      )
        add(
          "raw-color",
          line,
          cls
            .match(
              /\S*-(red|green|blue|yellow|orange|amber|emerald|sky|rose|gray|zinc|slate|neutral)-\d+\S*/g,
            )
            .join(" "),
        );
      if (
        ["Button", "LinkButton", "SelectTrigger", "Input"].includes(tag) &&
        /(^| )h-\d|h-\[/.test(cls)
      )
        add(
          "control-height-class",
          line,
          `${tag} ${cls.match(/\S*h-(\d+|\[[^\]]+\])/g)?.join(" ")}`,
        );
      if (
        tag === "Button" &&
        /(^| )w-full/.test(cls) &&
        !/size/.test(JSON.stringify(attr(el, "size")?.value ?? "")) &&
        attr(el, "role")?.value?.value !== "combobox"
      ) {
        let inForm = false;
        for (let a = path.parentPath; a; a = a.parentPath)
          if (a.isJSXElement() && /Footer|Auth/.test(nameOf(a.node.openingElement.name)))
            inForm = true;
        if (!inForm)
          add("full-width-button", line, "Button w-full outside an auth or footer block");
      }
      const size = attr(el, "size")?.value?.value;
      if (
        [
          "Button",
          "LinkButton",
          "SelectTrigger",
          "SegmentedControl",
          "ToggleGroup",
          "Toggle",
        ].includes(tag) &&
        /^(sm|icon-sm|xs|icon-xs)$/.test(size ?? "")
      ) {
        let inRow = false;
        for (let a = path.parentPath; a && !inRow; a = a.parentPath)
          if (
            (a.isArrowFunctionExpression() &&
              a.parentPath.isCallExpression() &&
              a.parentPath.node.callee.property?.name === "map") ||
            (a.isJSXElement() &&
              (rows.has(nameOf(a.node.openingElement.name)) ||
                /divide-y/.test(classOf(a.node.openingElement))))
          )
            inRow = true;
        let attrPath = path.parentPath;
        while (attrPath && !attrPath.isJSXAttribute() && !attrPath.isJSXOpeningElement())
          attrPath = attrPath.parentPath;
        const overlayClose =
          !!attrPath?.isJSXAttribute() &&
          attrPath.node.name.name === "render" &&
          nameOf(attrPath.parentPath.node.name).endsWith("Close");
        if (!inRow && !overlayClose && !rel.startsWith("components/shell"))
          add(/xs/.test(size) ? "xs-control" : "small-control", line, `${tag} size=${size}`);
      }
    },
  });
}

mkdirSync(out, { recursive: true });
writeFileSync(join(out, "static.json"), JSON.stringify(findings, null, 1));
const tally = {};
for (const f of findings) tally[f.rule] = (tally[f.rule] ?? 0) + 1;
console.log(findings.length, tally);
