import { useCallback, useEffect, useRef, useState } from 'react';

import { ErrorBoundary } from '../../components/ErrorBoundary';
import { ExpandAllContext } from '../../components/records/Disclosure';
import { RawJson } from '../../components/records/RecordBodies';
import { RecordRow } from '../../components/records/RecordRow';
import { RunHeader } from '../../components/records/RunHeader';
import { VirtualList, type VirtualListHandle } from '../../components/VirtualList';
import type { Row, Transcript as TranscriptModel } from './model';

export interface TranscriptProps {
  sessionId: string;
  model: TranscriptModel;
  seq: number | null;
  loading: boolean;
  live: boolean;
}

const rowKey = (row: Row) => row.key;

export function Transcript({ sessionId, model, seq, loading, live }: TranscriptProps) {
  const list = useRef<VirtualListHandle>(null);
  const [expandAll, setExpandAll] = useState(false);
  const [atEnd, setAtEnd] = useState(true);
  const stick = useRef(true);
  const placed = useRef(false);
  const total = model.rows.length;
  const targetRow = seq === null ? undefined : model.rowOfSeq.get(seq);

  useEffect(() => {
    if (loading || placed.current || total === 0) return;
    placed.current = true;
    if (targetRow !== undefined) {
      stick.current = false;
      list.current?.scrollToIndex(targetRow);
      requestAnimationFrame(() => {
        const row = model.rows[targetRow];
        if (row?.kind === 'record') document.getElementById(`rec-${row.record.seq}`)?.focus({ preventScroll: true });
      });
    } else {
      list.current?.scrollToEnd();
    }
  }, [loading, total, targetRow, model.rows]);

  useEffect(() => {
    if (placed.current && stick.current) list.current?.scrollToEnd();
  }, [total]);

  const onScroll = useCallback(() => {
    const end = list.current?.isAtEnd() ?? true;
    stick.current = end;
    setAtEnd(end);
  }, []);

  const render = useCallback(
    (row: Row, i: number) =>
      row.kind === 'run' ? (
        <RunHeader run={row.run} position={i + 1} total={total} />
      ) : (
        <ErrorBoundary
          fallback={
            <article className="record record-error" aria-label={`record ${row.record.seq}`}>
              <p>Record #{row.record.seq} could not be displayed. Its raw content follows, as escaped text.</p>
              <RawJson value={row.record} />
            </article>
          }
        >
          <RecordRow
            record={row.record}
            seqs={row.seqs}
            {...(row.result ? { result: row.result } : {})}
            sessionId={sessionId}
            highlighted={seq !== null && row.seqs.includes(seq)}
            position={i + 1}
            total={total}
          />
        </ErrorBoundary>
      ),
    [sessionId, seq, total],
  );

  return (
    <section className="transcript" aria-labelledby="transcript-h">
      <div className="transcript-bar">
        <h2 id="transcript-h">Transcript</h2>
        <button type="button" aria-pressed={expandAll} onClick={() => setExpandAll(!expandAll)}>
          {expandAll ? 'Collapse all tool calls and summaries' : 'Expand all tool calls and summaries'}
        </button>
        {live && !atEnd ? (
          <button type="button" onClick={() => list.current?.scrollToEnd()}>
            Jump to latest
          </button>
        ) : null}
      </div>
      <ExpandAllContext.Provider value={expandAll}>
        <VirtualList ref={list} items={model.rows} itemKey={rowKey} render={render} ariaLabel="Session transcript" onScroll={onScroll} />
      </ExpandAllContext.Provider>
      {loading ? <p role="status">Loading records…</p> : null}
    </section>
  );
}
