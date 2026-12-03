export type Issue = { rule: string; label: string; detail: string; where: string; box: number[] };
export type Sample = { kind: string; value: string; label: string; where: string };
export type Measured = { issues: Issue[]; samples: Sample[] };

export function measure(): Measured {
  const issues: Issue[] = [];
  const samples: Sample[] = [];
  const overlaySel =
    "[data-slot=dialog-content],[data-slot=alert-dialog-content],[data-slot=sheet-content],[data-slot=popover-content],[data-slot=dropdown-menu-content],[data-slot=select-content],[data-slot=combobox-content]";
  const rowSel =
    "table,[role=row],[role=listbox],[role=menu],li,[data-slot=item],[data-slot=command-item],[data-slot=dropdown-menu-content],[data-slot=select-content],header,[data-slot=sidebar]";
  const visible = (el: Element) => {
    const rect = el.getBoundingClientRect();
    const style = getComputedStyle(el);
    return (
      rect.width > 0 &&
      rect.height > 0 &&
      style.visibility !== "hidden" &&
      style.display !== "none" &&
      Number(style.opacity) > 0.05
    );
  };
  const open = [...document.querySelectorAll(overlaySel)].filter(
    (el) =>
      visible(el) && !el.hasAttribute("data-closed") && !el.querySelector("[data-slot=command]"),
  );
  const roots: Element[] = open.length ? open : [...document.querySelectorAll("main")];
  const within = (selector: string) =>
    roots
      .flatMap((root) => [...root.querySelectorAll(selector)])
      .filter((el) => visible(el) && !el.closest(".scalar-app"));
  const label = (el: Element) =>
    (el.getAttribute("aria-label") || (el as HTMLElement).innerText || el.textContent || "")
      .trim()
      .replace(/\s+/g, " ")
      .slice(0, 50);
  const titleOf = (box: Element) =>
    box.querySelector("[data-slot$=-title]")?.textContent?.trim().slice(0, 40) ?? "";
  const where = (el: Element) => {
    const parts: string[] = [];
    const box = el.closest(overlaySel);
    if (box)
      parts.push(`${box.getAttribute("data-slot")}${titleOf(box) ? ` "${titleOf(box)}"` : ""}`);
    for (
      let node = el.parentElement;
      node && node !== box && node !== document.body;
      node = node.parentElement
    ) {
      const heading = node.querySelector(
        ":scope > [data-slot=card-header] [data-slot=card-title], :scope > h2, :scope > h3, :scope > div > h2, :scope > div > h3, :scope > header h2, :scope > header h3, :scope > [data-slot=card-title]",
      );
      if (heading && !heading.contains(el)) {
        parts.push(`"${heading.textContent?.trim().slice(0, 40)}"`);
        break;
      }
    }
    return parts.join(" › ");
  };
  const add = (rule: string, el: Element, detail: string) => {
    const rect = el.getBoundingClientRect();
    issues.push({
      rule,
      label: label(el),
      detail,
      where: where(el),
      box: [rect.x, rect.y, rect.width, rect.height].map(Math.round),
    });
  };
  const sample = (kind: string, el: Element, value: string) =>
    samples.push({ kind, value, label: label(el).slice(0, 30), where: where(el) });
  const px = (value: string) => parseFloat(value) || 0;
  const textLines = (el: Element) => {
    const walker = document.createTreeWalker(el, NodeFilter.SHOW_TEXT);
    let most = 0;
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      if (!node.textContent?.trim() || !node.parentElement) continue;
      const style = getComputedStyle(node.parentElement);
      const lh = px(style.lineHeight) || px(style.fontSize) * 1.4;
      const range = document.createRange();
      range.selectNodeContents(node);
      const lines: number[] = [];
      for (const rect of [...range.getClientRects()].sort((x, y) => x.top - y.top))
        if (rect.width > 1 && (!lines.length || rect.top - lines[lines.length - 1]! > lh / 2))
          lines.push(rect.top);
      most = Math.max(most, lines.length);
    }
    return most;
  };
  const contentWidth = (el: Element) => {
    const range = document.createRange();
    range.selectNodeContents(el);
    return range.getBoundingClientRect().width;
  };
  const inRow = (el: Element) => !!el.parentElement?.closest(rowSel);
  const listRow = (el: Element) => {
    if (el.closest("[data-slot=setting-row]")) return false;
    const own = (el.textContent ?? "").trim().length;
    for (
      let node = el.parentElement, depth = 0;
      node?.parentElement && depth < 5;
      node = node.parentElement, depth++
    ) {
      const mine = new Set(node.classList);
      const alike = (other: Element) => {
        if (other === node || other.tagName !== node!.tagName) return false;
        const theirs = [...other.classList];
        const shared = theirs.filter((c) => mine.has(c)).length;
        return shared / Math.max(mine.size, theirs.length, 1) >= 0.6;
      };
      const same = [...node.parentElement.children].filter(alike);
      const style = getComputedStyle(node);
      const horizontal = /flex|grid/.test(style.display) && style.flexDirection !== "column";
      const divided =
        /divide-y/.test(node.parentElement.className) || px(style.borderBottomWidth) > 0;
      const boxed = (box: Element | null) =>
        !!box && (px(getComputedStyle(box).borderTopWidth) > 0 || /divide-y/.test(box.className));
      const carded = boxed(node.parentElement) || boxed(node.parentElement.parentElement);
      const texted = (node.textContent ?? "").trim().length > own + 3;
      if (texted && (horizontal || divided) && (same.length || (horizontal && carded))) return true;
    }
    return false;
  };
  const repeated = (el: Element) => {
    for (
      let node: Element | null = el, depth = 0;
      node?.parentElement && depth < 6;
      node = node.parentElement, depth++
    ) {
      const same = [...node.parentElement.children].filter(
        (other) => other.tagName === node!.tagName && other.className === node!.className,
      );
      if (same.length >= 3) return true;
    }
    return false;
  };
  const monoOrId = (el: Element, text: string) =>
    /mono/.test(getComputedStyle(el).fontFamily) || text.split(/\s+/).length < 4;

  if (
    document.querySelectorAll(
      "[data-slot=dialog-content]:not([data-confirm]),[data-slot=sheet-content]",
    ).length > 1
  )
    add(
      "stacked-overlays",
      open[open.length - 1] ?? document.body,
      [
        ...document.querySelectorAll(
          "[data-slot=dialog-content]:not([data-confirm]),[data-slot=sheet-content]",
        ),
      ]
        .map((box) => `${box.getAttribute("data-slot")} "${titleOf(box)}"`)
        .join(" over "),
    );

  const controlSel = [
    "[data-slot=button]",
    "[data-slot=input-group]",
    "input[data-slot=input]",
    "[data-slot=select-trigger]",
    "[data-slot=tabs-list]",
    "[data-slot=toggle-group]",
    "[data-slot=combobox-trigger]",
    "[data-slot=tags-input]",
  ].join(",");
  const controls = within(controlSel)
    .filter(
      (el) => !(el.matches("[data-slot=tabs-list]") && el.getAttribute("data-variant") === "line"),
    )
    .filter(
      (el) =>
        !el.parentElement?.closest(
          "[data-slot=input-group],[data-slot=tabs-list],[data-slot=toggle-group],table",
        ),
    );
  const groups = new Map<Element, Element[]>();
  for (const el of controls) {
    const parent = el.parentElement!;
    groups.set(parent, [...(groups.get(parent) ?? []), el]);
  }
  for (const els of groups.values()) {
    const rows: Element[][] = [];
    for (const el of els) {
      const r = el.getBoundingClientRect();
      const mid = r.top + r.height / 2;
      const row = rows.find((x) => {
        const f = x[0]!.getBoundingClientRect();
        return Math.abs(f.top + f.height / 2 - mid) <= 3;
      });
      if (row) row.push(el);
      else rows.push([el]);
    }
    for (const row of rows) {
      if (row.length < 2) continue;
      const font = (el: Element) => {
        const target = el.matches("[data-slot=input-group]")
          ? el.querySelector("input,textarea")
          : el.matches("[data-slot=tabs-list],[data-slot=toggle-group]")
            ? el.querySelector("[role=tab],[data-slot=toggle-group-item]")
            : el;
        return target ? getComputedStyle(target).fontSize : "";
      };
      const heights = new Set(row.map((el) => Math.round(el.getBoundingClientRect().height)));
      const fonts = new Set(
        row
          .filter((el) => (el as HTMLElement).innerText?.trim() || el.querySelector("input"))
          .map(font)
          .filter(Boolean),
      );
      const radii = new Set(
        row
          .filter((el) => !el.closest("[data-slot=button-group]"))
          .map((el) => getComputedStyle(el).borderTopLeftRadius),
      );
      const kinds: string[] = [];
      if (heights.size > 1) kinds.push(`heights ${[...heights].join("/")}`);
      if (fonts.size > 1) kinds.push(`fonts ${[...fonts].join("/")}`);
      if (radii.size > 1) kinds.push(`radius ${[...radii].join("/")}`);
      if (kinds.length)
        add(
          "row-mix",
          row[0]!,
          `${kinds.join(", ")}: ${row.map((el) => `${el.getAttribute("data-slot")} "${label(el).slice(0, 20)}"`).join(", ")}`,
        );
    }
  }

  const labelSel =
    "[data-slot=button],[role=tab],[data-slot=badge],th,[data-slot=toggle-group-item],[data-slot=sidebar-menu-button],[data-slot=dropdown-menu-item],[data-slot=select-item]";
  for (const el of within(labelSel)) {
    const text = label(el);
    if (!text) continue;
    if (textLines(el) > 1)
      add(
        "wrapped-label",
        el,
        `${textLines(el)} lines at ${Math.round(el.getBoundingClientRect().width)}px`,
      );
    const cut = [el, ...el.querySelectorAll("*")].find(
      (node) =>
        node instanceof HTMLElement &&
        node.scrollWidth > node.clientWidth + 1 &&
        getComputedStyle(node).overflowX === "hidden",
    );
    if (cut)
      add(
        "truncated-label",
        el,
        `${(cut as HTMLElement).scrollWidth}px in ${(cut as HTMLElement).clientWidth}px`,
      );
  }
  for (const el of within("[data-slot=field-label],label")) {
    const text = label(el);
    if (text && text.length < 40 && textLines(el) > 1)
      add("wrapped-label", el, `${textLines(el)} lines`);
  }

  const seen = new Set<Element>();
  for (const root of roots) {
    const statusBar = (el: Element) => {
      for (let a: Element | null = el, n = 0; a && n < 3; a = a.parentElement, n++) {
        const cs = getComputedStyle(a);
        if (cs.display === "flex" && px(cs.borderTopWidth) > 0 && px(cs.fontSize) === 12)
          return true;
      }
      return false;
    };
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const parent = node.parentElement;
      const text = node.textContent?.trim() ?? "";
      if (!parent || !text || seen.has(parent) || !visible(parent)) continue;
      if (
        parent.closest(
          "svg,pre,code,kbd,textarea,script,style,.cm-editor,.xterm,.scalar-app,[data-slot=code-block-content],[data-slot=chart]",
        )
      )
        continue;
      const size = px(getComputedStyle(parent).fontSize);
      if (size < 12) {
        seen.add(parent);
        add("tiny-text", parent, `${size}px`);
      } else if (
        size < 14 &&
        text.length >= 50 &&
        !parent.closest("table,[data-slot=badge],[role=row]") &&
        !repeated(parent) &&
        !monoOrId(parent, text) &&
        !(parent.textContent ?? "").includes(" · ") &&
        !statusBar(parent)
      ) {
        seen.add(parent);
        add("small-prose", parent, `${size}px, ${text.length} chars`);
      }
    }
  }

  for (const el of within(
    "[data-slot=button],[data-slot=select-trigger],input[data-slot=input],[data-slot=input-group]",
  )) {
    if (
      inRow(el) ||
      listRow(el) ||
      (el.closest("[data-slot=input-group]") !== el && el.closest("[data-slot=input-group]")) ||
      !!el.closest("[data-slot=input-group-addon]")
    )
      continue;
    const h = Math.round(el.getBoundingClientRect().height);
    const dense =
      !!el.closest("[data-slot=code-block],[data-slot=popover-content]") ||
      (/^\/(files|terminal|logs)(\/|$)/.test(location.pathname) && !el.closest("[role=dialog]"));
    if (h < 32 && !el.hasAttribute("data-chip") && !(h <= 24 && dense))
      add(h <= 24 ? "xs-control" : "small-control", el, `${h}px`);
    if (el.matches("[data-slot=button]")) {
      const style = getComputedStyle(el);
      const spare =
        el.getBoundingClientRect().width -
        contentWidth(el) -
        px(style.paddingLeft) -
        px(style.paddingRight);
      const stacked =
        innerWidth < 640 &&
        !!el.closest(
          "[data-slot=dialog-footer],[data-slot=sheet-footer],[data-slot=alert-dialog-footer]",
        );
      if (spare > 48 && contentWidth(el) > 0 && !stacked)
        add(
          "stretched-button",
          el,
          `${Math.round(el.getBoundingClientRect().width)}px for ${Math.round(contentWidth(el))}px of content`,
        );
      const icon = el.querySelector(":scope > svg");
      if (icon && h >= 32 && getComputedStyle(icon).animationName === "none") {
        const w = Math.round(icon.getBoundingClientRect().width);
        if (w && w !== 16) add("button-icon", el, `icon ${w}px in a ${h}px button`);
      }
    }
  }

  for (const el of within("[data-slot=button]")) {
    const parent = el.parentElement!;
    const siblings = [...parent.children].filter(visible);
    if (siblings[siblings.length - 1] !== el) continue;
    if (el.closest("[data-slot=alert-action]")) continue;
    const b = el.getBoundingClientRect();
    let boxed: Element | null = null;
    for (
      let node: Element | null = parent, depth = 0;
      node && depth < 4;
      node = node.parentElement, depth++
    ) {
      const r = node.getBoundingClientRect();
      if (Math.abs(r.right - b.right) > 40) break;
      const s = getComputedStyle(node);
      if (
        px(s.borderRightWidth) > 0 ||
        px(s.borderTopRightRadius) > 0 ||
        (s.backgroundColor !== "rgba(0, 0, 0, 0)" && s.backgroundColor !== "transparent")
      ) {
        boxed = node;
        break;
      }
    }
    if (
      !boxed ||
      boxed.matches(overlaySel) ||
      boxed.matches("main,[data-slot=sheet-footer],[data-slot=dialog-footer]")
    )
      continue;
    const r = boxed.getBoundingClientRect();
    const right = r.right - b.right;
    const bottom = r.bottom - b.bottom;
    const top = b.top - r.top;
    if (bottom < 16 && Math.abs(top - bottom) <= 2 && Math.abs(right - bottom) > 3)
      add("row-gap", el, `right ${Math.round(right)}px, top/bottom ${Math.round(bottom)}px`);
  }

  for (const table of within("table")) {
    const columns = new Map<number, Map<string, string>>();
    for (const row of table.querySelectorAll("tbody tr")) {
      [...row.children].forEach((cell, index) => {
        const walker = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
        let node = walker.nextNode();
        while (node && !/[\p{L}\d]/u.test(node.textContent ?? "")) node = walker.nextNode();
        if (!node?.parentElement) return;
        const size = getComputedStyle(node.parentElement).fontSize;
        const sizes = columns.get(index) ?? new Map<string, string>();
        if (!sizes.has(size)) sizes.set(size, node.textContent!.trim().slice(0, 20));
        columns.set(index, sizes);
      });
    }
    for (const [index, sizes] of columns)
      if (sizes.size > 1)
        add(
          "table-column-fonts",
          table,
          `column ${index + 1}: ${[...sizes].map(([s, t]) => `${s} "${t}"`).join(" vs ")}`,
        );
    for (const row of [...table.querySelectorAll("tbody tr")].slice(0, 5)) {
      const sizes = new Map<string, string>();
      const cells = [...row.children];
      const name = Math.max(
        0,
        cells
          .slice(0, 2)
          .findIndex((c) =>
            [...c.querySelectorAll(".font-medium")].some((el) => !el.closest("[data-slot=button]")),
          ),
      );
      for (const cell of cells.slice(name + 1)) {
        const walker = document.createTreeWalker(cell, NodeFilter.SHOW_TEXT);
        let node = walker.nextNode();
        while (node && !/[\p{L}\d]/u.test(node.textContent ?? "")) node = walker.nextNode();
        if (
          !node?.parentElement ||
          node.parentElement.closest(
            "[data-slot=badge],[data-slot=button],[role=tab],[role=radio],[data-slot=toggle-group],[data-slot=select-trigger]",
          )
        )
          continue;
        const size = getComputedStyle(node.parentElement).fontSize;
        if (!sizes.has(size)) sizes.set(size, node.textContent!.trim().slice(0, 20));
      }
      if (sizes.size > 1) {
        add(
          "table-row-fonts",
          table,
          `values after the name: ${[...sizes].map(([s, t]) => `${s} "${t}"`).join(" vs ")}`,
        );
        break;
      }
    }
    const heads = [...table.querySelectorAll("thead th")];
    if (heads.length && table.querySelector("tbody tr td:not([colspan])")) {
      const first = table.querySelector("tbody tr td:not([colspan])")!;
      const pad = (el: Element) => getComputedStyle(el).paddingLeft;
      if (pad(heads[0]!) !== pad(first))
        add("table-padding", table, `first header ${pad(heads[0]!)}, first cell ${pad(first)}`);
    }
  }

  for (const parent of new Set(within("[data-slot=button]").map((el) => el.parentElement!))) {
    const buttons = [...parent.children].filter(
      (el) => el.matches("[data-slot=button]") && visible(el),
    );
    if (buttons.length < 2 || buttons.length > 6 || inRow(parent)) continue;
    const words = buttons.map(
      (el) =>
        new Set(
          label(el)
            .toLowerCase()
            .split(/[^\p{L}\d_]+/u)
            .filter((w) => w.length >= 5),
        ),
    );
    const options =
      buttons.length >= 3 && buttons.every((b) => b.className === buttons[0]!.className);
    if (options) continue;
    const bare = (el: Element) => label(el).replace(/\s*[−+-]\s*$/u, "");
    const adds = (el: Element) => !!el.querySelector("svg.lucide-plus");
    for (let i = 0; i < words.length; i++)
      for (let j = i + 1; j < words.length; j++) {
        const shared = [...words[i]!].filter((w) => words[j]!.has(w));
        if (bare(buttons[i]!) === bare(buttons[j]!)) continue;
        if (adds(buttons[i]!) !== adds(buttons[j]!)) continue;
        if (shared.length)
          add(
            "duplicate-action",
            buttons[j]!,
            `"${label(buttons[i]!)}" and "${label(buttons[j]!)}" share "${shared.join(", ")}"`,
          );
      }
  }

  const kinds: [string, string][] = [
    ["sheet-title", "[data-slot=sheet-title]"],
    ["dialog-title", "[data-slot=dialog-title],[data-slot=alert-dialog-title]"],
    ["card-title", "[data-slot=card-title]"],
    ["empty-title", "[data-slot=empty-title]"],
    ["empty-description", "[data-slot=empty-description]"],
    ["field-label", "[data-slot=field-label]"],
    ["field-description", "[data-slot=field-description]"],
    ["th", "th"],
    ["tab", "[role=tab]"],
  ];
  for (const [kind, selector] of kinds)
    for (const el of within(selector)) {
      const s = getComputedStyle(el);
      sample(kind, el, `${s.fontSize} ${s.fontWeight}`);
    }
  for (const el of within("[data-slot=button]")) {
    if (inRow(el)) continue;
    sample(
      `button:${el.getAttribute("data-variant") ?? ""}`,
      el,
      `${Math.round(el.getBoundingClientRect().height)}px ${getComputedStyle(el).fontSize}`,
    );
  }
  for (const el of within("[data-slot=sheet-content]"))
    sample("sheet-width", el, `${Math.round(el.getBoundingClientRect().width)}px`);
  for (const el of within("[data-slot=dialog-content]"))
    sample("dialog-width", el, `${Math.round(el.getBoundingClientRect().width)}px`);

  return { issues, samples };
}
