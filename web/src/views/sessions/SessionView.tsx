import { useEffect, useMemo } from 'react';
import { useParams, useSearchParams } from 'react-router-dom';

import { ErrorNotice } from '../../components/ErrorNotice';
import { LiveProposalsProvider } from '../../components/records/live';
import { Text } from '../../components/Text';
import { formatInt } from '../../format';
import { Composer } from './Composer';
import { SessionHeader } from './SessionHeader';
import { SidePanel } from './SidePanel';
import { Transcript } from './Transcript';
import { buildTranscript } from './model';
import { useSession, type FollowStatus } from './useSession';

function FollowBanner({ follow }: { follow: FollowStatus }) {
  switch (follow.state) {
    case 'idle':
      return null;
    case 'connecting':
      return <p className="follow follow-pending" role="status">Connecting to live updates…</p>;
    case 'live':
      return <p className="follow follow-live" role="status">Live: new records appear as they arrive.</p>;
    case 'reconnecting':
      return (
        <p className="follow follow-pending" role="status">
          Live updates were interrupted. Reconnecting from the last record received, so no record is missed.
        </p>
      );
    case 'stopped':
      switch (follow.reason.kind) {
        case 'VisibilityLost':
          return (
            <div className="follow follow-stopped" role="alert">
              <p>
                <strong>Live updates stopped.</strong> Reason: <code>VisibilityLost</code>.
              </p>
              <p>
                The agent read a namespace you aren&apos;t allowed to read pod logs in, so this session is no longer yours to follow. Nothing
                after that point is shown, and the view will not retry on its own.
              </p>
            </div>
          );
        case 'Deleted':
          return (
            <div className="follow follow-stopped" role="alert">
              <p>
                <strong>Live updates stopped.</strong> This session was deleted. What is shown is what was loaded before.
              </p>
            </div>
          );
        case 'Refused':
          return (
            <div className="follow follow-stopped">
              <ErrorNotice error={follow.reason.error} doing="follow this session live" />
            </div>
          );
      }
  }
}

export interface SessionViewProps {
  reconnectDelay?: (attempt: number) => number;
}

export function SessionView({ reconnectDelay }: SessionViewProps = {}) {
  const { id = '' } = useParams();
  const [params] = useSearchParams();
  const seqParam = params.get('seq');
  const seq = seqParam !== null && /^\d+$/.test(seqParam) ? Number(seqParam) : null;
  const runParam = params.get('run') || null;
  const session = useSession(id, reconnectDelay ? { reconnectDelay } : {});
  const { summary, records } = session;
  const model = useMemo(() => buildTranscript(records, summary?.currentRun), [records, summary?.currentRun]);

  useEffect(() => {
    document.title = summary ? `${summary.title || summary.id} · Kaddie` : 'Session · Kaddie';
  }, [summary]);

  if (session.error) {
    return (
      <div className="view">
        <h1>Session</h1>
        <ErrorNotice error={session.error} doing="open this session" onRetry={session.reload} />
      </div>
    );
  }
  if (!summary) {
    return (
      <div className="view">
        <h1>Session</h1>
        <p role="status">Loading session…</p>
      </div>
    );
  }

  const current = summary.currentRun;
  const run = current ? model.runs.get(current.id) : undefined;
  const live = session.follow.state === 'live' || session.follow.state === 'connecting' || session.follow.state === 'reconnecting';
  const missingSeq = seq !== null && !session.loading && !model.rowOfSeq.has(seq);

  return (
    <LiveProposalsProvider>
      <div className="view session-view">
        <SessionHeader summary={summary} records={records} />
        {summary.integrity === 'IntegrityFailed' ? (
          <div className="banner banner-integrity" role="alert">
            <strong>Integrity check failed.</strong> The hash chain of this session&apos;s records is broken, so what is shown may have been
            altered or cut short. Don&apos;t rely on it, and tell an operator.
          </div>
        ) : null}
        <FollowBanner follow={session.follow} />
        {missingSeq ? (
          <p role="status">
            Record #{seq} is not in this session, which has {formatInt(summary.lastSeq)} records.
          </p>
        ) : null}
        <div className="session-grid">
          <div className="session-main">
            <Transcript sessionId={summary.id} model={model} seq={seq} loading={session.loading} live={live} />
            {current ? (
              <p className="run-progress" role="status">
                <strong>Run in progress:</strong> <Text value={current.id} />, attempt {current.attempt}, <Text value={current.state} />.
                {run ? (
                  <>
                    {' '}
                    Turns {run.turns}, tool calls {run.toolCalls}, input tokens {formatInt(run.inputTokens)}, proposals {run.proposals}.
                  </>
                ) : null}
                {summary.followUpPending ? ' A follow-up run is queued.' : ''}
              </p>
            ) : null}
            <Composer sessionId={summary.id} runInProgress={current !== undefined} />
          </div>
          <SidePanel summary={summary} records={records} runParam={runParam} />
        </div>
      </div>
    </LiveProposalsProvider>
  );
}
