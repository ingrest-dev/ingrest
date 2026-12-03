export function findProblems() {
  const overlays =
    "[data-slot=dialog-content],[data-slot=alert-dialog-content],[data-slot=sheet-content],[data-slot=popover-content],[data-slot=dropdown-menu-content],[data-slot=select-content]";
  const controls =
    "[data-slot=input],[data-slot=select-trigger],[data-slot=tags-input],[data-slot=badge][data-size=lg],header [data-slot=button],header [data-slot=sidebar-trigger]";
  const problems: string[] = [];
  const visible = (el: Element) => {
    const rect = el.getBoundingClientRect();
    const style = getComputedStyle(el);
    return (
      rect.width > 0 &&
      rect.height > 0 &&
      style.visibility !== "hidden" &&
      style.display !== "none" &&
      !(el.getAttribute("aria-hidden") === "true" && style.opacity === "0")
    );
  };
  const name = (el: Element) =>
    `${el.tagName.toLowerCase()}${el.getAttribute("data-slot") ? `[${el.getAttribute("data-slot")}]` : ""} "${(el.textContent ?? "").trim().slice(0, 40)}"`;
  const clipped = (el: Element, stop: Element) => {
    for (let node = el.parentElement; node && node !== stop; node = node.parentElement) {
      if (getComputedStyle(node).overflowX !== "visible") return true;
    }
    return false;
  };

  if (document.documentElement.scrollWidth > innerWidth + 1) {
    const scrolls = (el: Element) => {
      for (let node = el.parentElement; node; node = node.parentElement) {
        if (
          /auto|scroll/.test(getComputedStyle(node).overflowX) &&
          node !== document.documentElement &&
          node !== document.body
        )
          return true;
      }
      return false;
    };
    const wide = [...document.querySelectorAll("main *")].filter(
      (el) => visible(el) && el.getBoundingClientRect().right > innerWidth + 1 && !scrolls(el),
    );
    const culprit = wide.find((el) => !wide.some((other) => other !== el && el.contains(other)));
    problems.push(
      `page scrolls sideways: ${document.documentElement.scrollWidth} > ${innerWidth}: ${culprit ? name(culprit) : "unknown"}`,
    );
  }

  for (const box of document.querySelectorAll(overlays)) {
    if (!visible(box) || box.hasAttribute("data-closed")) continue;
    const limit = box.getBoundingClientRect();
    if (limit.right > innerWidth + 1 || limit.left < -1)
      problems.push(`overlay leaves the screen: ${name(box)}`);
    if (!(box as HTMLElement).innerText.trim() && !box.querySelector("input,svg,img,canvas"))
      problems.push(`empty overlay: ${box.getAttribute("data-slot")}`);
    if (box.matches("[data-slot=dialog-content],[data-slot=alert-dialog-content]")) {
      const probe = document.createElement("div");
      probe.style.height = "1px";
      probe.innerHTML = '<div style="width:3000px;height:1px"></div>';
      box.append(probe);
      const widened = probe.getBoundingClientRect().right > limit.right + 1;
      probe.remove();
      if (widened) problems.push(`wide content stretches ${name(box)}`);
    }
    for (const el of box.querySelectorAll("*")) {
      if (!visible(el) || clipped(el, box)) continue;
      const rect = el.getBoundingClientRect();
      if (rect.right > limit.right + 1 || rect.left < limit.left - 1) {
        problems.push(`overflows ${box.getAttribute("data-slot")}: ${name(el)}`);
        break;
      }
    }
  }

  const rows = new Map<string, Element[]>();
  for (const el of document.querySelectorAll(controls)) {
    if (!visible(el) || !el.parentElement) continue;
    const rect = el.getBoundingClientRect();
    const key = `${el.closest("header") ? "header" : "page"}:${Math.round(rect.top)}`;
    rows.set(key, [...(rows.get(key) ?? []), el]);
  }
  for (const row of rows.values()) {
    const heights = new Set(row.map((el) => Math.round(el.getBoundingClientRect().height)));
    if (heights.size > 1)
      problems.push(
        `controls in one row differ in height: ${[...heights].join(", ")}: ${name(row[0]!)}`,
      );
  }

  for (const el of document.querySelectorAll("[data-slot=tags-input]")) {
    if (visible(el) && el.getBoundingClientRect().height < 32)
      problems.push(`tags input is lower than an input: ${name(el)}`);
  }

  const ringOf = (el: Element) => {
    const cls = ` ${typeof el.className === "string" ? el.className : ""} `;
    if (cls.includes(" focus-visible:ring-inset ")) return 0;
    const ring = / focus-visible:ring-(?:(\d+)|\[(\d+)px\]) /.exec(cls);
    if (ring) return Number(ring[1] ?? ring[2]);
    if (/ (?:focus-visible:)?outline-(?:none|hidden) /.test(cls)) return 0;
    return 2;
  };
  const focusable =
    'a[href],button:not(:disabled),input:not([type=hidden]):not(:disabled),textarea:not(:disabled),select:not(:disabled),[tabindex]:not([tabindex="-1"])';
  for (const el of document.querySelectorAll(focusable)) {
    if (!visible(el) || el.closest("[inert],[aria-hidden=true],[data-slot=api-reference]"))
      continue;
    const ring = ringOf(el);
    if (!ring) continue;
    const r = el.getBoundingClientRect();
    const excused = new Set<string>();
    for (let node = el.parentElement; node && node !== document.body; node = node.parentElement) {
      const style = getComputedStyle(node);
      const ox = style.overflowX !== "visible";
      const oy = style.overflowY !== "visible";
      if (!ox && !oy) continue;
      const box = node.getBoundingClientRect();
      const left = box.left + parseFloat(style.borderLeftWidth);
      const top = box.top + parseFloat(style.borderTopWidth);
      const right = left + node.clientWidth;
      const bottom = top + node.clientHeight;
      const acrossX = r.right > left && r.left < right;
      const acrossY = r.bottom > top && r.top < bottom;
      const room = (side: "left" | "right" | "top" | "bottom", gap: number) => {
        if (excused.has(side) || gap < -0.5 || gap >= ring - 0.5) return true;
        const horizontal = side === "left" || side === "right";
        const scrolls = horizontal
          ? node.scrollWidth > node.clientWidth
          : node.scrollHeight > node.clientHeight;
        const edge = {
          left: r.left - left + node.scrollLeft,
          right: node.scrollWidth - node.scrollLeft - (r.right - left),
          top: r.top - top + node.scrollTop,
          bottom: node.scrollHeight - node.scrollTop - (r.bottom - top),
        }[side];
        const padded =
          scrolls &&
          edge >= ring - 0.5 &&
          /auto|scroll/.test(horizontal ? style.overflowX : style.overflowY) &&
          parseFloat(style.getPropertyValue(`scroll-padding-${side}`)) >= ring;
        if (padded) excused.add(side);
        return padded;
      };
      const sides = [
        ox && acrossY && !room("left", r.left - left) && "left",
        ox && acrossY && !room("right", right - r.right) && "right",
        oy && acrossX && !room("top", r.top - top) && "top",
        oy && acrossX && !room("bottom", bottom - r.bottom) && "bottom",
      ].filter(Boolean);
      if (sides.length) {
        problems.push(`focus ring clipped (${sides.join(", ")}): ${name(el)} in ${name(node)}`);
        break;
      }
    }
  }

  const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const parent = node.parentElement;
    if (!parent || parent.closest("pre,code,script,style,[data-slot=code-block-content],textarea"))
      continue;
    const text = node.textContent ?? "";
    if (/Invalid Date|\bNaN\b|\[object Object\]|^undefined$/.test(text) && visible(parent))
      problems.push(`broken text "${text.trim().slice(0, 50)}" in ${name(parent)}`);
  }
  return [...new Set(problems)];
}
