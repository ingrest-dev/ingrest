export async function swipe(from: Element, dy: number) {
  const r = from.getBoundingClientRect();
  const x = r.left + r.width / 2;
  const y = r.top + r.height / 2;
  const base = {
    pointerId: 7,
    pointerType: "mouse",
    isPrimary: true,
    bubbles: true,
    cancelable: true,
    composed: true,
  };
  const at = (cy: number, buttons: number) => ({
    ...base,
    clientX: x,
    clientY: cy,
    buttons,
    button: 0,
  });
  from.dispatchEvent(new PointerEvent("pointerdown", at(y, 1)));
  for (let i = 1; i <= 12; i++) {
    const cy = y + (dy * i) / 12;
    const target = document.elementFromPoint(x, Math.min(cy, innerHeight - 1)) ?? from;
    target.dispatchEvent(new PointerEvent("pointermove", at(cy, 1)));
    await new Promise((r) => requestAnimationFrame(r));
  }
  const end = document.elementFromPoint(x, Math.min(y + dy, innerHeight - 1)) ?? from;
  end.dispatchEvent(new PointerEvent("pointerup", at(y + dy, 0)));
}
