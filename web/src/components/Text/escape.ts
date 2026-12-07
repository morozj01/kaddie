const SPECIAL = /[\p{Cf}\p{Co}\p{Cs}\p{Cc}\u2028\u2029]/gu;

export type Segment = { escape: false; text: string } | { escape: true; text: string };

export function escapeCodePoint(cp: number): string {
  return `\\u{${cp.toString(16).toUpperCase()}}`;
}

export function segments(value: string): Segment[] {
  const out: Segment[] = [];
  let last = 0;
  let pendingEscapes = '';
  const flushEscapes = () => {
    if (pendingEscapes) out.push({ escape: true, text: pendingEscapes });
    pendingEscapes = '';
  };
  for (const m of value.matchAll(SPECIAL)) {
    const ch = m[0];
    if (ch === '\n' || ch === '\t') continue;
    const at = m.index;
    if (at > last) {
      flushEscapes();
      out.push({ escape: false, text: value.slice(last, at) });
    }
    pendingEscapes += escapeCodePoint(ch.codePointAt(0) ?? 0);
    last = at + ch.length;
  }
  flushEscapes();
  if (last < value.length) out.push({ escape: false, text: value.slice(last) });
  return out;
}

export function escaped(value: string): string {
  return segments(value)
    .map((s) => s.text)
    .join('');
}
