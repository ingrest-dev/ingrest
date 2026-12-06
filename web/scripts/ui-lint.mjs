import process from "node:process";
import console from "node:console";
import { URL } from "node:url";
import { existsSync, readFileSync, readdirSync, statSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { parseSync, traverse } from "@babel/core";

const root = new URL("..", import.meta.url).pathname;
const src = join(root, "src");
const baselinePath = join(root, "scripts/ui-lint.baseline.json");
const stock = join(src, "components/ui") + "/";
const kit = join(src, "components/kit");
const datetime = join(src, "composables/datetime.ts");
const familyFile = join(src, "lib/family.ts");
const ifaceInput = join(src, "components/InterfaceInput.tsx");
const nodeFiles = new Set([
  join(src, "composables/node.ts"),
  join(src, "composables/nodeSwitch.ts"),
]);

const messages = {
  "family-label":
    "IP version label typed by hand (`IPv4`, `IPv4 · IPv6`, `IPv4 and IPv6`). Every place used to word both versions its own way. Choose versions with FamilyControl and print them with familyLabel or familyName from @/lib/family.",
  "iface-input":
    "Free text input for a network interface. The host list is one request away and a typo there silently matches nothing. Use InterfaceInput (suggests the node's interfaces, keeps a typed name) for one interface, ListenPicker for several.",
  "primitive-override":
    "className on a primitive sets its height, padding, radius, font size or weight, background, border or tone. Stock primitives own their look and the next `shadcn add` keeps it, so a call-site override drifts from every other use of the same control. Pick a `variant`/`size`; if none fits and the look repeats, build it once in components/kit and show it on /ui. Layout classes (flex, grid, gap, w-*, min-w-*, max-w-*, margins, self-*, col-span-*), `font-mono` and min-h/max-h on Textarea are fine.",
  "raw-text-size":
    "Arbitrary or removed font size (`text-[13px]`, `[font-size:12px]`, `text-body`, `text-2xs`, `text-3xs`, `text-lead`, `text-metric`). The app uses the stock Tailwind scale only, so text lines up with the stock primitives in every place. Use `text-xs` (Mira body), `text-sm`, `text-base`, `text-lg`, `text-xl` or `text-2xl`.",
  "raw-color":
    "Raw palette color (`bg-red-500`, `text-neutral-400`, `bg-white`, `text-[#e7000b]`, `rgba(...)` in a class). It ignores the theme, so it breaks in dark mode and drifts from the tokens. Use a token: `foreground`, `muted-foreground`, `background`, `card`, `muted`, `border`, `primary`, `destructive`, `success`, `warning`/`warning-fg`/`warning-bg`, `info`, `severity-high`, `chart-1..5`, `terminal`.",
  "raw-size":
    "Arbitrary radius, ring or small fixed size (`rounded-[10px]`, `ring-[3px]`, `h-[30px]`, `gap-[6px]`). It escapes the spacing scale, so neighbours stop lining up. Use the Tailwind scale (`h-7`, `gap-1.5`, `rounded-md`); arbitrary values stay only for layout widths and grid columns.",
  "direct-toast":
    "Calls the toast manager directly. Toast texts, timeouts and the sudo-cancel rule live in one place, so a direct call drifts from the rest. Use notifySuccess, notifyError, notifyWarning, notifyInfo, notifyAction or notifyCheck from @/composables/feedback.",
  "kit-import":
    "Imports a stock primitive that has a kit counterpart. The kit version carries behaviour the app relies on (held tabs, Select labels, warning tones, button spinner), so the stock one silently behaves differently. Import from @/components/kit/<name> instead.",
  "set-current-node":
    "Calls setCurrentNode outside composables/nodeSwitch. Query keys are not node-scoped: only `useSwitchNode` resets the cache in the same tick and AppLayout remounts the page by node, so no view sees the previous node's data. Use `useSwitchNode()`.",
  "sudo-cancel-text":
    'Compares an error message with "sudo canceled". The text is an implementation detail of composables/sudo. Use `isSudoCanceled(err)`.',
  "kpi-by-hand":
    "A strip of counters or facts built by hand (a grid on a `bg-border` fill with `gap-px` cells, `KpiCard` outside `KpiStrip`, or a grid of cards that each show a big semibold tabular number). Hand-made strips drift in padding, type size and dividers, and leave a grey hole on an odd count. Use `KpiStrip` (`dense` inside sheets).",
  "facts-by-hand":
    "A facts strip under a sheet header built by hand (a bordered `px-5` grid of label and value pairs). Hand-made copies drifted in value size, weight, gaps and padding. Use `FactGrid` (`columns={5}` for short numbers).",
  "fake-badge":
    "A styled span/div that looks like a badge (small height, padding, radius and fill or border). It drifts from the real Badge in size and tone. Use `Badge` from @/components/kit/badge with a variant.",
  "menu-label-outside-group":
    "A group label outside its group. Base UI renders GroupLabel parts (menus, Select, Combobox) only inside their Group and throws error #31 when the menu opens, which takes the page down. Wrap the label and the items it names in the matching group (DropdownMenuGroup, ContextMenuGroup, MenubarGroup, SelectGroup, ComboboxGroup).",
  "native-datalist":
    "Native <datalist> renders an unstyled browser popup that ignores the theme and the keyboard model. Use `SuggestInput` (free value with hints) or `SearchSelect` (pick from server data).",
  "spinner-swap":
    "A Spinner that replaces an icon without `swap` animates the button width, so the button jumps. Pass `swap` to the Spinner from @/components/kit/spinner.",
  "row-click":
    "TableRow with onClick. A mouse-only row is out of reach for the keyboard, and hand-made key handlers drifted (Enter only, no Space). Pass `onActivate` to kit TableRow: it makes the row focusable and opens it on click, Enter and Space.",
  "raw-button":
    "Raw <button>. It misses the focus ring, disabled state and sizes of the stock Button. Use `Button`, `TextButton` (inline text action), `LinkButton` (navigation), `RowButton` (hit area of a whole row, step or nav item), `ToggleGroup`, `SegmentedControl` or `ChoiceTile`. A raw <button> is fine only in components/kit and as the `render` element of a primitive (Tile, Item, Radio).",
  "card-header-in-page":
    "CardHeader in page content. Section titles sit above the card (`ListCard`, `FormSection`), so cards stay one level and titles line up across pages. Pass `title`/`description`/`action` to ListCard or FormSection.",
  "destructive-entry":
    'Button `variant="destructive"` outside a dialog or sheet footer. The red button is the confirm of a destructive dialog only, so the page shows one red action at the moment of no return. Entry points are `outline` (with text) or `ghost` (icon in a row), or a `variant="destructive"` menu item.',
  "small-control":
    'Control with `size="sm"` or `icon-sm` outside a list or table row. The panel was written for Mira (28 px controls); Nova is 32 px, so forms, cards, sheets and empty states use the default size and controls in one block share one height. Drop the size; keep `sm` only for actions inside a row (TableCell, Item, li, a `divide-y` list).',
  "sheet-width-class":
    "SheetContent width through a class (`sm:max-w-[640px]`). Kit `SheetContent` owns the widths, so every sheet of one kind is as wide as the others. Pass `size` (`sm` default, `md` detail, `lg` wide content, `xl` a whole object).",
  "selection-variant":
    'A `Button` whose variant swaps with a selection (`variant={on ? "default" : "outline"}`). A 32 px button reads as an action, and the swapped fill is the only cue for its state. Pick a value with kit `Chip`, a `Select`/`SearchSelect`/`SearchMultiSelect` or a picker; an on/off is kit `Toggle`.',
  "xs-control":
    "A 24 px (`xs`/`icon-xs`) button outside a dense toolbar. Row actions are `sm`/`icon-sm`, everything else `default`; 24 px is for the dense places listed in docs/ui.md (log, file and terminal toolbars, picker breadcrumbs, panel headers, code block actions) and for kit `Chip`.",
  "error-alert-by-hand":
    'An error alert built by hand (`Alert variant="destructive"` with only `CircleAlert` and `AlertDescription`). Copies drifted in wrapping: long ids or multi-line errors overflowed in some. Use `ErrorAlert` from @/components/kit/alert; keep the hand-built form only with a title, an action or a description of its own layout (mono, a list, `break-all`).',
  "row-name-small":
    "A row name at `text-xs font-medium` over a muted `text-xs` line. Rows follow SitesPage: the name is `text-sm font-medium`, the muted second line `text-xs`. A label with a hint and a control on the right is a `SettingRow`. Dense logs (audit, files, terminal) keep `text-xs`.",
  "table-row-border":
    "`TableRow` with its own border colour. Rows share the stock divider, like `SitesPage`; a lighter `border-accent` makes one table look different from the next.",
  "small-prose":
    "`text-xs` on a paragraph, field label or description. Nova body text is `text-sm`: a text someone reads to decide (hints, descriptions, empty states, labels) is `text-sm`, muted where secondary. `text-xs` is for secondary values inside a row, badges and counters.",
  "raw-date-format":
    "Formats a date without composables/datetime.ts. It ignores the time and date formats from Settings, Profile. Use `formatTime`/`formatDay`/`formatDateTime` from @/composables/datetime, or `formatDate`/`formatRelative` from @/composables/feedback.",
};

const primitives = new Set(["Button", "LinkButton", "Input", "Textarea", "SelectTrigger", "Badge"]);
const smallTargets = new Set([
  "Button",
  "LinkButton",
  "SelectTrigger",
  "SegmentedControl",
  "ToggleGroup",
  "Toggle",
]);
const rowTags = new Set([
  "TableCell",
  "TableRow",
  "TableHead",
  "TableHeader",
  "Item",
  "ItemActions",
  "ItemContent",
  "ItemDescription",
  "li",
  "CommandItem",
  "DropdownMenuItem",
  "SelectItem",
  "Badge",
]);
const descriptions = new Set([
  "FieldDescription",
  "CardDescription",
  "EmptyDescription",
  "DialogDescription",
  "SheetDescription",
  "AlertDescription",
  "AlertDialogDescription",
  "FieldError",
  "FieldLabel",
  "Label",
]);
const palette =
  "red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose|slate|gray|zinc|neutral|stone|mauve|olive|mist|taupe";
const colorPrefix =
  "bg|text|border(?:-[xytrblse])?|ring|ring-offset|outline|fill|stroke|from|via|to|divide|placeholder|decoration|shadow|accent|caret|inset-shadow|inset-ring";
const rawPalette = new RegExp(
  `^(?:${colorPrefix})-(?:(?:${palette})-\\d{2,3}|black|white)(?:/\\S+)?$`,
);
const rawColorValue = /\[[^\]]*(?:#[0-9a-f]{3,8}\b|rgba?\(|hsla?\(|oklch\(|oklab\(|color:)/i;
const rawTextSize =
  /^(?:text-\[(?:[\d.]|length:|calc\(|clamp\()|\[font-size:[\d.]|text-(?:3xs|2xs|body|lead|metric)(?:\/|$))/;
const rawSize =
  /^-?(?:rounded(?:-[a-z]+)?-\[\d|ring-\[\d|(?:h|min-h|size|p[xytrbl]?|gap(?:-[xy])?)-\[(?:[1-9]|[1-5]\d|6[0-4])px\])/;
const textLayout =
  /^text-(?:left|center|right|justify|start|end|wrap|nowrap|balance|pretty|ellipsis|clip)$/;
const shape =
  /^-?(?:h|min-h|max-h|size|p|px|py|pt|pr|pb|pl|ps|pe|rounded|border|ring|outline|shadow|bg|leading|tracking)(?:-|$)|^font-(?:thin|extralight|light|normal|medium|semibold|bold|extrabold|black|sans|serif)$/;
const textSize = /^text-(?:xs|sm|base|lg|[2-9]?xl|\[|\()/;

function utility(token) {
  let depth = 0;
  let start = 0;
  for (let i = 0; i < token.length; i++) {
    const c = token[i];
    if (c === "[" || c === "(") depth++;
    else if (c === "]" || c === ")") depth--;
    else if (c === ":" && depth === 0) start = i + 1;
  }
  return token.slice(start).replace(/^!|!$/g, "");
}

function tokens(text) {
  return text.split(/\s+/).filter(Boolean).map(utility);
}

function name(node) {
  if (node.type === "JSXIdentifier") return node.name;
  if (node.type === "JSXMemberExpression") return `${name(node.object)}.${node.property.name}`;
  return "";
}

function attr(opening, key) {
  return opening.attributes.find((a) => a.type === "JSXAttribute" && a.name.name === key);
}

function classTokens(path) {
  const out = [];
  if (!path) return out;
  const value = path.get("value");
  if (value.isStringLiteral()) return tokens(value.node.value);
  value.traverse({
    StringLiteral(p) {
      out.push(...tokens(p.node.value));
    },
    TemplateElement(p) {
      out.push(...tokens(p.node.value.cooked ?? p.node.value.raw));
    },
  });
  return out;
}

function classAttr(path) {
  return path.get("attributes").find((a) => a.isJSXAttribute() && a.node.name.name === "className");
}

const dense =
  /\/(components\/(files|ui|shell)\/|components\/kit\/(chip|combobox-chip)\.tsx|components\/DirPicker\.tsx|components\/cron\/CronDetailSheet\.tsx|components\/deploy\/AppLog\.tsx|components\/procs\/ProcessDetailSheet\.tsx|components\/stacks\/StackSheet\.tsx|pages\/(FilesPage|LogsPage|TerminalPage|UiPage)\.tsx)/;

function selectionVariant(p, text) {
  const v = attr(p.node, "variant")?.value;
  if (v?.type !== "JSXExpressionContainer" || v.expression.type !== "ConditionalExpression")
    return false;
  const { test, consequent, alternate } = v.expression;
  if (consequent.type !== "StringLiteral" || alternate.type !== "StringLiteral") return false;
  const values = [consequent.value, alternate.value];
  if (!values.some((x) => x === "default" || x === "secondary")) return false;
  if (!values.some((x) => x === "outline" || x === "ghost")) return false;
  if (attr(p.node, "aria-pressed")) return true;
  const click = attr(p.node, "onClick")?.value?.expression;
  if (click) {
    const body = text.slice(click.start, click.end).replace(/^\(\)\s*=>\s*\{?\s*/, "");
    if (body.startsWith("toggle")) return true;
  }
  const fn = p.findParent(
    (a) =>
      (a.isArrowFunctionExpression() || a.isFunctionExpression()) &&
      a.parentPath.isCallExpression() &&
      a.parentPath.node.callee.property?.name === "map",
  );
  if (!fn) return false;
  const params = fn.node.params.filter((x) => x.type === "Identifier").map((x) => x.name);
  const uses = (n) =>
    !!n && params.some((name) => new RegExp(`\\b${name}\\b`).test(text.slice(n.start, n.end)));
  if (test.type === "BinaryExpression" && test.operator === "===")
    return (
      test.left.type !== "StringLiteral" &&
      test.right.type !== "StringLiteral" &&
      uses(test.left) !== uses(test.right)
    );
  if (test.type === "CallExpression" && test.callee.property?.name === "includes")
    return uses(test.arguments[0]);
  return false;
}

function overlayClose(p) {
  const holder = p.parentPath?.parentPath?.parentPath;
  return (
    !!holder?.isJSXAttribute() &&
    holder.node.name.name === "render" &&
    name(holder.parentPath.node.name).endsWith("Close")
  );
}

function chrome(file) {
  return file.includes("/components/shell/") || file.endsWith("/pages/UiPage.tsx");
}

const labelledControls = new Set([
  "Input",
  "Textarea",
  "Select",
  "SearchSelect",
  "SegmentedControl",
  "RadioGroup",
  "TagsInput",
  "SuggestInput",
  "PasswordInput",
]);

const hintKey = /\bt\(\s*["'`][\w.${}]*(?:[hH]int|[nN]ote|[fF]ootnote|[eE]xplain)\b/;

function inRowTag(p) {
  for (let a = p.parentPath.parentPath; a; a = a.parentPath) {
    if (a.isJSXElement() && rowTags.has(name(a.get("openingElement").node.name))) return true;
  }
  return false;
}

function mapped(a) {
  return (
    a.isArrowFunctionExpression() &&
    a.parentPath.isCallExpression() &&
    a.parentPath.node.callee.type === "MemberExpression" &&
    a.parentPath.node.callee.property.name === "map"
  );
}

function inRow(p) {
  for (let a = p.parentPath.parentPath; a; a = a.parentPath) {
    if (mapped(a)) return true;
    if (!a.isJSXElement()) continue;
    const el = a.get("openingElement");
    if (name(el.node.name) === "SettingRow") return false;
    if (rowTags.has(name(el.node.name))) return true;
    if (classTokens(classAttr(el)).includes("divide-y")) return true;
  }
  return false;
}

function renderElement(p) {
  const up = p.parentPath.findParent((x) => x.isJSXAttribute() || x.isJSXElement());
  return up?.isJSXAttribute() && up.node.name.name === "render";
}

function check(file, text) {
  const found = {};
  const add = (rule, line, detail) => (found[rule] ??= []).push({ line, detail });
  const tsx = file.endsWith(".tsx");

  for (const [i, line] of text.split("\n").entries()) {
    if (file !== datetime)
      for (const m of line.matchAll(
        /Intl\.DateTimeFormat|toLocaleTimeString|toLocaleDateString|hour12|new Date\([^)]*\)\.toLocaleString/g,
      ))
        add("raw-date-format", i + 1, m[0]);
    if (!text.includes("export function isSudoCanceled") && line.includes('=== "sudo canceled"'))
      add("sudo-cancel-text", i + 1, '"sudo canceled"');
    if (!nodeFiles.has(file) && /\bsetCurrentNode\(/.test(line))
      add("set-current-node", i + 1, "setCurrentNode(");
  }
  if (tsx)
    for (const m of text.matchAll(
      /<Spinner\b(?![^>]*\bswap\b)[^>]*\/>\s*\)?\s*:\s*\(?\s*<(?:[A-Z]\w*|Dynamic)\b/g,
    ))
      add("spinner-swap", text.slice(0, m.index).split("\n").length, "Spinner without swap");

  const ast = parseSync(text, {
    configFile: false,
    babelrc: false,
    filename: file,
    parserOpts: { plugins: tsx ? ["typescript", "jsx"] : ["typescript"] },
  });

  const family = (value, line) => {
    const v = value.trim();
    if (file !== familyFile && /^IPv4(\s*(\+|·|,|\/|and)\s*IPv6)?$/.test(v))
      add("family-label", line, v);
  };

  const scan = (value, line) => {
    for (const t of tokens(value)) {
      if (rawTextSize.test(t)) add("raw-text-size", line, t);
      else if (rawPalette.test(t) || rawColorValue.test(t)) add("raw-color", line, t);
      else if (rawSize.test(t)) add("raw-size", line, t);
    }
  };

  traverse(ast, {
    ImportDeclaration(p) {
      if (
        p.node.source.value === "@/components/ui/toast" &&
        !file.endsWith("composables/feedback.ts") &&
        p.node.specifiers.some((x) => x.imported?.name === "toast")
      )
        add("direct-toast", p.node.loc.start.line, "toast from @/components/ui/toast");
      const m = /^@\/components\/ui\/([a-z-]+)$/.exec(p.node.source.value);
      if (
        m &&
        !file.startsWith(kit + "/") &&
        (existsSync(join(kit, `${m[1]}.tsx`)) || existsSync(join(kit, m[1], "index.ts")))
      )
        add(
          "kit-import",
          p.node.loc.start.line,
          `@/components/ui/${m[1]} -> @/components/kit/${m[1]}`,
        );
      p.skip();
    },
    ExportNamedDeclaration(p) {
      if (p.node.source) p.get("source").skip();
    },
    ExportAllDeclaration(p) {
      p.skip();
    },
    StringLiteral(p) {
      scan(p.node.value, p.node.loc.start.line);
      family(p.node.value, p.node.loc.start.line);
    },
    TemplateElement(p) {
      scan(p.node.value.cooked ?? p.node.value.raw, p.node.loc.start.line);
      family(p.node.value.cooked ?? p.node.value.raw, p.node.loc.start.line);
    },
    JSXText(p) {
      family(p.node.value, p.node.loc.start.line);
      p.skip();
    },
    JSXOpeningElement(p) {
      const tag = name(p.node.name);
      const line = p.node.loc.start.line;
      {
        const own = classTokens(classAttr(p));
        if (
          own.includes("font-medium") &&
          own.includes("text-xs") &&
          !own.includes("font-mono") &&
          !own.includes("tabular-nums") &&
          !dense.test(file) &&
          p.parentPath.isJSXElement()
        ) {
          const siblings = p.parentPath.parentPath.node.children ?? [];
          const at = siblings.indexOf(p.parentPath.node);
          const next = siblings.slice(at + 1).find((n) => n.type === "JSXElement");
          const prev = siblings
            .slice(0, at)
            .reverse()
            .find((n) => n.type === "JSXElement");
          const keyed =
            prev && /text-muted-foreground/.test(text.slice(prev.start, prev.openingElement.end));
          if (next && !keyed) {
            const words = [];
            for (const a of next.openingElement.attributes)
              if (a.type === "JSXAttribute" && a.name.name === "className") {
                const v = a.value;
                if (v?.type === "StringLiteral") words.push(...v.value.split(/\s+/));
                else if (v?.type === "JSXExpressionContainer")
                  words.push(...text.slice(v.start, v.end).split(/[\s"'`]+/));
              }
            if (words.includes("text-muted-foreground") && words.includes("text-xs"))
              add("row-name-small", line, `<${tag}> name at text-xs`);
          }
        }
      }
      if (tag === "button" && !file.startsWith(kit + "/") && !renderElement(p))
        add("raw-button", line, "<button>");
      if (tag === "datalist") add("native-datalist", line, "<datalist>");
      if (tag === "Input" && file !== ifaceInput) {
        const id = attr(p.node, "id")?.value ?? attr(p.node, "name")?.value;
        if (id?.type === "StringLiteral" && /iface|interface/i.test(id.value))
          add("iface-input", line, `<Input id="${id.value}">`);
      }
      if (tag === "TableRow" && !file.startsWith(kit + "/") && attr(p.node, "onClick"))
        add("row-click", line, "<TableRow onClick>");
      if (tag === "Alert" && !file.startsWith(kit + "/")) {
        const variant = attr(p.node, "variant")?.value;
        const kids = p.parentPath.node.children.filter(
          (n) => !(n.type === "JSXText" && !n.value.trim()),
        );
        const desc = kids[1]?.type === "JSXElement" ? kids[1] : null;
        const extra = desc
          ? classTokens(
              classAttr(
                p.parentPath
                  .get("children")
                  .find((c) => c.node === desc)
                  .get("openingElement"),
              ),
            ).filter((t) => !["break-words", "wrap-anywhere", "whitespace-pre-wrap"].includes(t))
          : [];
        if (
          variant?.type === "StringLiteral" &&
          variant.value === "destructive" &&
          kids.length === 2 &&
          kids[0].type === "JSXElement" &&
          kids[0].openingElement.selfClosing &&
          ["CircleAlert", "CircleX"].includes(name(kids[0].openingElement.name)) &&
          desc &&
          name(desc.openingElement.name) === "AlertDescription" &&
          !extra.length
        )
          add("error-alert-by-hand", line, "<Alert destructive> with only a description");
      }
      const menuLabel = /^(DropdownMenu|ContextMenu|Menubar|Select|Combobox)Label$/.exec(tag);
      if (menuLabel) {
        let grouped = false;
        for (let a = p.parentPath.parentPath; a && !grouped; a = a.parentPath) {
          if (a.isJSXElement() && name(a.node.openingElement.name) === `${menuLabel[1]}Group`)
            grouped = true;
        }
        if (!grouped) add("menu-label-outside-group", line, `<${tag}>`);
      }
      if (tag === "CardHeader") add("card-header-in-page", line, "<CardHeader>");
      if (tag === "KpiCard" && !file.endsWith("/components/KpiStrip.tsx"))
        add("kpi-by-hand", line, "<KpiCard>");
      {
        const words = classTokens(classAttr(p));
        if (words.includes("gap-px") && words.includes("bg-border") && words.includes("grid"))
          add("kpi-by-hand", line, `<${tag}> grid bg-border gap-px`);
        if (
          words.includes("grid") &&
          !/\/components\/(KpiCard|KpiStrip|metrics\/MetricCard)\.tsx$|\/pages\/UiPage\.tsx$/.test(
            file,
          )
        ) {
          let big = 0;
          let chart = false;
          p.parentPath.traverse({
            JSXElement(q) {
              const n = name(q.node.openingElement.name);
              if (/^(MetricChart|Progress|SegmentBar|Sparkline)$/.test(n)) chart = true;
              if (
                q.node.openingElement.attributes.some(
                  (a) => a.type === "JSXAttribute" && a.name.name === "style",
                )
              )
                chart = true;
              const w = classTokens(classAttr(q.get("openingElement")));
              if (
                !w.includes("tabular-nums") ||
                !w.includes("font-semibold") ||
                !w.some((x) => /^text-(lg|xl|2xl|3xl)$/.test(x))
              )
                return;
              let depth = 0;
              let mapped = false;
              for (let a = q.parentPath; a && a !== p.parentPath; a = a.parentPath) {
                if (a.isJSXElement()) depth++;
                if (a.isCallExpression() && a.node.callee.property?.name === "map") mapped = true;
              }
              if (depth <= 4) big += mapped ? 2 : 1;
            },
          });
          if (big >= 2 && !chart) add("kpi-by-hand", line, `<${tag}> grid of big numbers`);
        }
        if (
          !file.endsWith("/components/FactGrid.tsx") &&
          words.includes("grid") &&
          words.includes("border-b") &&
          words.includes("px-5") &&
          words.some((w) => /^grid-cols-[45]$/.test(w))
        )
          add("facts-by-hand", line, `<${tag}> ${words.join(" ")}`);
      }
      if (tag === "div" || tag === "span") {
        const words = classTokens(classAttr(p));
        const small =
          words.some((w) => /^h-(4|4\.5|5|5\.5|6|7)$/.test(w)) ||
          (words.includes("py-0.5") && words.some((w) => /^text-(xs|\[)/.test(w)));
        if (
          small &&
          !file.startsWith(kit + "/") &&
          !words.some((w) => /^(w-full|flex-1|grow)$/.test(w)) &&
          words.some((w) => w.startsWith("px-")) &&
          words.some((w) => w.startsWith("rounded")) &&
          words.some((w) => /^(bg-|border)/.test(w))
        )
          add("fake-badge", line, `<${tag}> ${words.join(" ")}`);
      }
      if (
        tag === "TableRow" &&
        /[\s"'`]border-(?!b\b|t\b|0\b)[a-z]/.test(text.slice(p.node.start, p.node.end))
      )
        add("table-row-border", line, "<TableRow> border colour");
      if (tag === "SheetContent" && classTokens(classAttr(p)).some((t) => /(^|:)max-w-/.test(t)))
        add("sheet-width-class", line, "<SheetContent> max-w class");
      if (primitives.has(tag) && !file.startsWith(kit + "/")) {
        const link = attr(p.node, "variant")?.value?.value === "link";
        const bad = classTokens(classAttr(p)).filter((t) => {
          if (t === "font-mono" || textLayout.test(t)) return false;
          if (tag === "Textarea" && /^(?:min|max)-h-/.test(t)) return false;
          if (shape.test(t) || textSize.test(t)) return true;
          return t.startsWith("text-") && !link;
        });
        if (bad.length) add("primitive-override", line, `<${tag}> ${bad.join(" ")}`);
      }
      if (tag === "Button" && attr(p.node, "variant")?.value?.value === "destructive") {
        let footer = false;
        for (let a = p.parentPath.parentPath; a && !footer; a = a.parentPath) {
          if (a.isJSXElement() && name(a.node.openingElement.name).endsWith("Footer"))
            footer = true;
        }
        if (!footer) add("destructive-entry", line, '<Button variant="destructive">');
      }
      if (tag === "Button" && !file.startsWith(kit + "/") && selectionVariant(p, text))
        add("selection-variant", line, "<Button variant={selected ? … : …}>");
      const size = attr(p.node, "size")?.value?.value;
      if (
        (tag === "Button" || tag === "LinkButton") &&
        (size === "xs" || size === "icon-xs") &&
        !dense.test(file) &&
        !p.findParent(
          (a) => a.isJSXElement() && name(a.node.openingElement.name) === "CodeBlockActions",
        )
      )
        add("xs-control", line, `<${tag} size="${size}">`);
      if (
        smallTargets.has(tag) &&
        (size === "sm" || size === "icon-sm") &&
        !chrome(file) &&
        !inRow(p) &&
        !overlayClose(p)
      )
        add("small-control", line, `<${tag} size="${size}">`);
      if (tag === "p" || descriptions.has(tag)) {
        const cls = classTokens(classAttr(p));
        if (
          cls.includes("text-xs") &&
          !cls.some((t) => t === "font-mono" || t === "truncate") &&
          !inRow(p)
        )
          add("small-prose", line, `<${tag}> text-xs`);
      } else if (/^(span|div|label)$/.test(tag)) {
        const cls = classTokens(classAttr(p));
        if (
          cls.includes("text-xs") &&
          !cls.some((t) => /^(font-mono|tabular-nums)$/.test(t)) &&
          !inRowTag(p)
        ) {
          const siblings = (p.parentPath.parentPath?.node?.children ?? []).filter(
            (c) => c.type === "JSXElement",
          );
          const next = siblings[siblings.indexOf(p.parent) + 1];
          if (next && labelledControls.has(name(next.openingElement.name)))
            add("small-prose", line, `<${tag}> text-xs labels <${name(next.openingElement.name)}>`);
        }
        const body = text.slice(p.parent.start, p.parent.end);
        if (
          cls.includes("text-xs") &&
          cls.includes("text-muted-foreground") &&
          !cls.some((t) => /^(font-mono|truncate|tabular-nums)$/.test(t)) &&
          hintKey.test(body) &&
          !(cls.includes("border-t") && /\bt\(\s*["'`][\w.]*\.(?:count|shown)\b/.test(body)) &&
          !inRowTag(p)
        )
          add("small-prose", line, `<${tag}> text-xs on a hint`);
      }
    },
  });
  return found;
}

function walk(dir, out = []) {
  for (const entry of readdirSync(dir)) {
    const p = join(dir, entry);
    if (statSync(p).isDirectory()) {
      if (p + "/" === stock || p.endsWith("/api/gen") || p.endsWith("/locales")) continue;
      walk(p, out);
    } else if (/\.tsx?$/.test(p) && !/\.test\.tsx?$/.test(p) && !p.endsWith(".d.ts")) out.push(p);
  }
  return out;
}

const counts = {};
const details = {};
for (const file of walk(src)) {
  const found = check(file, readFileSync(file, "utf8"));
  for (const [rule, list] of Object.entries(found)) {
    const key = `${relative(root, file)}#${rule}`;
    counts[key] = list.length;
    details[key] = list;
  }
}

const sorted = (o) => Object.fromEntries(Object.entries(o).sort(([a], [b]) => a.localeCompare(b)));
const baseline = existsSync(baselinePath) ? JSON.parse(readFileSync(baselinePath, "utf8")) : {};
const worse = Object.entries(counts).filter(([k, n]) => n > (baseline[k] ?? 0));
const better = Object.keys(baseline).filter((k) => (counts[k] ?? 0) < baseline[k]);

function report() {
  const byRule = {};
  for (const [k, n] of worse) {
    const [file, rule] = k.split("#");
    (byRule[rule] ??= []).push({ file, n, was: baseline[k] ?? 0, list: details[k] });
  }
  for (const [rule, files] of Object.entries(byRule)) {
    console.error(`\nui-lint ${rule}: ${messages[rule]}`);
    for (const { file, n, was, list } of files) {
      console.error(`  ${file}: ${n} (baseline ${was})`);
      for (const { line, detail } of list) console.error(`    ${file}:${line} ${detail}`);
    }
  }
  console.error("\nRules: ../docs/ui.md. Fix the new findings; the baseline never grows.");
}

const listAt = process.argv.indexOf("--list");
if (listAt >= 0) {
  const only = process.argv[listAt + 1];
  for (const [k, list] of Object.entries(sorted(details))) {
    const [file, rule] = k.split("#");
    if (only && rule !== only) continue;
    for (const { line, detail } of list) console.log(`${rule} ${file}:${line} ${detail}`);
  }
  process.exit(0);
}

if (process.argv.includes("--update")) {
  if (worse.length) {
    report();
    console.error("\nui-lint --update refuses to raise a count. Nothing written.");
    process.exit(1);
  }
  writeFileSync(baselinePath, JSON.stringify(sorted(counts), null, 2) + "\n");
  console.error(`ui-lint: baseline lowered for ${better.length} entries`);
  process.exit(0);
}

if (worse.length) report();
if (better.length)
  console.error(
    `ui-lint: ${better.length} entries improved, run "node scripts/ui-lint.mjs --update" to lower the baseline`,
  );
process.exit(worse.length || better.length ? 1 : 0);
