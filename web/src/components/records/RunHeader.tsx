import { memo } from 'react';

import { formatInt, formatTime } from '../../format';
import type { RunInfo } from '../../views/sessions/model';
import { Text } from '../Text';

export const RunHeader = memo(function RunHeader({ run, position, total }: { run: RunInfo; position: number; total: number }) {
  const limit = (budget: string) => run.budgetHits.find((b) => b.budget === budget)?.limit;
  const counter = (label: string, value: number, budget?: string) => {
    const l = budget ? limit(budget) : undefined;
    return (
      <span className="counter">
        {label} {formatInt(value)}
        {l !== undefined ? ` of ${formatInt(l)}` : ''}
      </span>
    );
  };
  return (
    <article className="run-header" aria-posinset={position} aria-setsize={total} aria-label={`Run ${run.id}`} data-run={run.id}>
      <p className="run-title">
        <strong>Run</strong> <Text value={run.id} /> · attempt {run.attempt}
        {run.queuedBy ? (
          <>
            {' '}
            · queued by <Text value={run.queuedBy} />
            {run.reason ? (
              <>
                {' '}
                (<Text value={run.reason} />)
              </>
            ) : null}
          </>
        ) : null}
        {' · '}state <Text value={run.state} />
        {run.ended ? (
          <>
            {' '}
            · ended <time dateTime={run.ended.at}>{formatTime(run.ended.at)}</time>: <Text value={run.ended.outcome} />, reason{' '}
            <Text value={run.ended.reason} />
          </>
        ) : null}
      </p>
      <p className="run-counters">
        {counter('Turns', run.turns, 'maxTurns')} {counter('Tool calls', run.toolCalls, 'maxToolCalls')}{' '}
        {counter('Input tokens', run.inputTokens, 'maxInputTokensPerRun')} {counter('Proposals', run.proposals)}
      </p>
      {run.budgetHits.length > 0 ? (
        <p className="run-budget">
          Stopped by a budget: <Text value={run.budgetHits.map((b) => `${b.budget} (limit ${b.limit})`).join(', ')} />
        </p>
      ) : null}
      {run.resumes.length > 0 ? (
        <ul className="run-resumes">
          {run.resumes.map((r) => (
            <li key={r.seq}>
              Resumed as attempt {r.attempt} after <Text value={r.reason} /> (record {r.seq})
            </li>
          ))}
        </ul>
      ) : null}
    </article>
  );
});
