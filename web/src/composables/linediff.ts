export type LineMark = "+" | "~" | "-";

const LIMIT = 4_000_000;

const KEEP = 1 << 18;
let table: Uint32Array | undefined;

export function lineMarks(base: string, text: string): Map<number, LineMark> {
  const a = base.split("\n");
  const b = text.split("\n");
  const marks = new Map<number, LineMark>();
  if (base === text) return marks;
  let start = 0;
  while (start < a.length && start < b.length && a[start] === b[start]) start++;
  let endA = a.length;
  let endB = b.length;
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) {
    endA--;
    endB--;
  }
  const n = endA - start;
  const m = endB - start;
  if (n * m > LIMIT) {
    for (let j = start; j < endB; j++) marks.set(j + 1, "~");
    return marks;
  }
  const ids = new Map<string, number>();
  const idOf = (line: string) => {
    let id = ids.get(line);
    if (id === undefined) ids.set(line, (id = ids.size));
    return id;
  };
  const ia = Int32Array.from({ length: n }, (_, i) => idOf(a[start + i]!));
  const ib = Int32Array.from({ length: m }, (_, j) => idOf(b[start + j]!));
  const w = m + 1;
  const size = (n + 1) * w;
  const dp = size > KEEP ? new Uint32Array(size) : (table ??= new Uint32Array(KEEP));
  if (size <= KEEP) dp.fill(0, n * w, size);
  for (let i = n - 1; i >= 0; i--) {
    const row = i * w;
    const next = row + w;
    const ai = ia[i];
    dp[row + m] = 0;
    for (let j = m - 1; j >= 0; j--) {
      dp[row + j] =
        ai === ib[j] ? dp[next + j + 1]! + 1 : Math.max(dp[next + j]!, dp[row + j + 1]!);
    }
  }
  let i = 0;
  let j = 0;
  let del = 0;
  const added: number[] = [];
  const flush = () => {
    const mark: LineMark = del > 0 ? "~" : "+";
    for (const k of added) marks.set(start + k + 1, mark);
    if (del > 0 && added.length === 0) marks.set(Math.min(start + j + 1, b.length), "-");
    del = 0;
    added.length = 0;
  };
  while (i < n || j < m) {
    if (i < n && j < m && ia[i] === ib[j]) {
      flush();
      i++;
      j++;
    } else if (j < m && (i >= n || dp[i * w + j + 1] >= dp[(i + 1) * w + j])) {
      added.push(j);
      j++;
    } else {
      del++;
      i++;
    }
  }
  flush();
  return marks;
}
