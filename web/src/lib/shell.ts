export function shellQuote(v: string) {
  return `'${v.replaceAll("'", `'\\''`)}'`;
}
