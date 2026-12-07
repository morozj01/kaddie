import type { ApiClient } from './client';
import { ApiError } from './errors';
import type { FollowEndReason, SessionSummary, WireRecord } from './types';

export interface SseFrame {
  id?: string;
  event: string;
  data: string;
}

export class SseParser {
  private buf = '';
  private id: string | undefined;
  private event = '';
  private data: string[] = [];
  private sawData = false;

  feed(chunk: string): SseFrame[] {
    this.buf += chunk;
    const frames: SseFrame[] = [];
    let nl: number;
    while ((nl = this.buf.search(/\r\n|\r|\n/)) !== -1) {
      const line = this.buf.slice(0, nl);
      const sep = this.buf.startsWith('\r\n', nl) ? 2 : 1;
      // A bare CR at the very end of the buffer might be half of a CRLF.
      if (sep === 1 && this.buf[nl] === '\r' && nl + 1 === this.buf.length) break;
      this.buf = this.buf.slice(nl + sep);
      const frame = this.line(line);
      if (frame) frames.push(frame);
    }
    return frames;
  }

  private line(line: string): SseFrame | null {
    if (line === '') {
      if (!this.sawData && this.event === '') {
        this.id = undefined;
        return null;
      }
      const f: SseFrame = { event: this.event || 'message', data: this.data.join('\n') };
      if (this.id !== undefined) f.id = this.id;
      this.id = undefined;
      this.event = '';
      this.data = [];
      this.sawData = false;
      return f;
    }
    if (line.startsWith(':')) return null;
    const colon = line.indexOf(':');
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? '' : line.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);
    if (field === 'id') this.id = value;
    else if (field === 'event') this.event = value;
    else if (field === 'data') {
      this.data.push(value);
      this.sawData = true;
    }
    return null;
  }
}

export interface FollowHandlers {
  onRecord(rec: WireRecord): void;
  onSummary(sum: SessionSummary): void;
}

export type FollowResult =
  | { kind: 'end'; reason: FollowEndReason }
  | { kind: 'closed' };

function parseJson(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

// The browser's EventSource can't carry the Authorization header, so this reads the response body itself.
export async function followSession(
  api: ApiClient,
  sessionId: string,
  lastSeq: number,
  handlers: FollowHandlers,
  signal: AbortSignal,
  onOpen?: () => void,
): Promise<FollowResult> {
  const res = await api.stream(`/api/sessions/${encodeURIComponent(sessionId)}/follow`, {
    signal,
    headers: lastSeq > 0 ? { 'Last-Event-ID': String(lastSeq) } : {},
  });
  if (!res.body) throw new ApiError(res.status, 'NoBody', 'the follow stream has no body');
  onOpen?.();
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  const parser = new SseParser();
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) return { kind: 'closed' };
      for (const f of parser.feed(decoder.decode(value, { stream: true }))) {
        const data = parseJson(f.data);
        if (f.event === 'record' && data && typeof data === 'object') handlers.onRecord(data as WireRecord);
        else if (f.event === 'summary' && data && typeof data === 'object') handlers.onSummary(data as SessionSummary);
        else if (f.event === 'end') {
          const reason = (data as { reason?: unknown } | undefined)?.reason;
          return { kind: 'end', reason: typeof reason === 'string' ? reason : 'Unknown' };
        }
      }
    }
  } finally {
    void reader.cancel().catch(() => undefined);
  }
}
