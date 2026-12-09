const nonce = document.querySelector<HTMLMetaElement>('meta[property="csp-nonce"]')?.nonce;

if (nonce) {
  const stamp = (el: Element) => {
    if (el.localName === "style" && (el instanceof HTMLElement || el instanceof SVGElement)) {
      el.nonce = nonce;
    }
    return el;
  };
  const proto = Document.prototype;
  proto.createElement = new Proxy(
    Reflect.get(proto, "createElement") as Document["createElement"],
    {
      apply: (create, self, args) => stamp(Reflect.apply(create, self, args) as Element),
    },
  );
  proto.createElementNS = new Proxy(
    Reflect.get(proto, "createElementNS") as Document["createElementNS"],
    {
      apply: (create, self, args) => stamp(Reflect.apply(create, self, args) as Element),
    },
  );
}
