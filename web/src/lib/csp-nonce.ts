const nonce = document.querySelector<HTMLMetaElement>('meta[property="csp-nonce"]')?.nonce;

if (nonce) {
  const create = Document.prototype.createElement;
  Document.prototype.createElement = function (
    this: Document,
    tag: string,
    options?: ElementCreationOptions,
  ) {
    const el = create.call(this, tag, options);
    if (tag.toLowerCase() === "style") el.nonce = nonce;
    return el;
  } as typeof Document.prototype.createElement;

  const createNS = Document.prototype.createElementNS;
  Document.prototype.createElementNS = function (
    this: Document,
    ns: string | null,
    name: string,
    options?: string | ElementCreationOptions,
  ) {
    const el = createNS.call(this, ns, name, options as ElementCreationOptions);
    if (el.localName === "style" && "nonce" in el) (el as HTMLElement | SVGElement).nonce = nonce;
    return el;
  } as typeof Document.prototype.createElementNS;
}
