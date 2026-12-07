import { useCallback, useEffect, useReducer, useRef } from 'react';

import { ApiError, isApiError } from '../../api/errors';
import { followSession } from '../../api/sse';
import type { FollowEndReason, SessionSummary, WireRecord } from '../../api/types';
import { useApi, useSessionsApi } from '../../services';

export type FollowStatus =
  | { state: 'idle' }
  | { state: 'connecting' }
  | { state: 'live' }
  | { state: 'reconnecting'; because: string }
  | { state: 'stopped'; reason: StopReason };

export type StopReason =
  | { kind: 'VisibilityLost' }
  | { kind: 'Deleted' }
  | { kind: 'Refused'; error: ApiError };

export interface SessionState {
  loading: boolean;
  error: ApiError | null;
  summary: SessionSummary | null;
  records: WireRecord[];
  follow: FollowStatus;
}

type Action =
  | { type: 'reset' }
  | { type: 'page'; summary: SessionSummary; records: WireRecord[] }
  | { type: 'loaded' }
  | { type: 'error'; error: ApiError }
  | { type: 'record'; record: WireRecord }
  | { type: 'summary'; summary: SessionSummary }
  | { type: 'follow'; follow: FollowStatus };

const initial: SessionState = { loading: true, error: null, summary: null, records: [], follow: { state: 'idle' } };

function reducer(s: SessionState, a: Action): SessionState {
  switch (a.type) {
    case 'reset':
      return initial;
    case 'page': {
      const lastSeq = s.records[s.records.length - 1]?.seq ?? 0;
      const fresh = a.records.filter((r) => r.seq > lastSeq);
      return { ...s, summary: a.summary, records: fresh.length > 0 ? [...s.records, ...fresh] : s.records };
    }
    case 'loaded':
      return { ...s, loading: false };
    case 'error':
      return { ...s, loading: false, error: a.error };
    case 'record': {
      const lastSeq = s.records[s.records.length - 1]?.seq ?? 0;
      return a.record.seq > lastSeq ? { ...s, records: [...s.records, a.record] } : s;
    }
    case 'summary':
      return { ...s, summary: a.summary };
    case 'follow':
      return { ...s, follow: a.follow };
  }
}

const PAGE = 500;
const BACKOFF_MS = [500, 1000, 2000, 5000, 10000];

export interface UseSessionOptions {
  reconnectDelay?: (attempt: number) => number;
}

export function endAction(reason: FollowEndReason): 'stop' | 'reconnect' {
  return reason === 'VisibilityLost' || reason === 'Deleted' ? 'stop' : 'reconnect';
}

export function useSession(sessionId: string, opts: UseSessionOptions = {}): SessionState & { reload: () => void } {
  const api = useApi();
  const sessions = useSessionsApi();
  const [state, dispatch] = useReducer(reducer, initial);
  const [epoch, reload] = useReducer((n: number) => n + 1, 0);
  const delay = opts.reconnectDelay ?? ((n: number) => BACKOFF_MS[Math.min(n, BACKOFF_MS.length - 1)] ?? 10000);

  const delayRef = useRef(delay);
  delayRef.current = delay;

  useEffect(() => {
    const ctl = new AbortController();
    dispatch({ type: 'reset' });
    let held = 0;

    const sleep = (ms: number) =>
      new Promise<void>((resolve) => {
        const t = setTimeout(resolve, ms);
        ctl.signal.addEventListener('abort', () => (clearTimeout(t), resolve()), { once: true });
      });

    async function load(): Promise<boolean> {
      let from = 0;
      for (;;) {
        const page = await sessions.get(sessionId, from, PAGE, ctl.signal);
        if (ctl.signal.aborted) return false;
        dispatch({ type: 'page', summary: page.summary, records: page.records });
        const last = page.records[page.records.length - 1];
        if (last) held = Math.max(held, last.seq);
        from = page.nextSeq;
        if (!page.more) return true;
      }
    }

    async function follow(): Promise<void> {
      let attempt = 0;
      while (!ctl.signal.aborted) {
        dispatch({ type: 'follow', follow: attempt === 0 ? { state: 'connecting' } : { state: 'reconnecting', because: 'the stream ended' } });
        try {
          const result = await followSession(
            api,
            sessionId,
            held,
            {
              onRecord: (rec) => {
                if (rec.seq <= held) return;
                if (rec.seq !== held + 1) throw new GapError();
                held = rec.seq;
                dispatch({ type: 'record', record: rec });
              },
              onSummary: (summary) => dispatch({ type: 'summary', summary }),
            },
            ctl.signal,
            () => {
              attempt = 0;
              dispatch({ type: 'follow', follow: { state: 'live' } });
            },
          );
          if (ctl.signal.aborted) return;
          if (result.kind === 'end' && endAction(result.reason) === 'stop') {
            dispatch({ type: 'follow', follow: { state: 'stopped', reason: { kind: result.reason === 'Deleted' ? 'Deleted' : 'VisibilityLost' } } });
            return;
          }
        } catch (e) {
          if (ctl.signal.aborted) return;
          if (isApiError(e) && (e.status === 401 || e.status === 403 || e.status === 404)) {
            if (e.status !== 401) dispatch({ type: 'follow', follow: { state: 'stopped', reason: { kind: 'Refused', error: e } } });
            return;
          }
        }
        dispatch({ type: 'follow', follow: { state: 'reconnecting', because: 'the stream ended' } });
        await sleep(delayRef.current(attempt));
        attempt += 1;
      }
    }

    void (async () => {
      try {
        if (!(await load())) return;
        dispatch({ type: 'loaded' });
      } catch (e) {
        if (!ctl.signal.aborted) dispatch({ type: 'error', error: isApiError(e) ? e : new ApiError(0, 'Unknown', 'the request failed') });
        return;
      }
      await follow();
    })();

    return () => ctl.abort();
  }, [api, sessions, sessionId, epoch]);

  return { ...state, reload: useCallback(() => reload(), []) };
}

class GapError extends Error {
  constructor() {
    super('a record was missing from the stream');
  }
}
