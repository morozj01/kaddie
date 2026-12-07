import { memo } from 'react';

import type { WireRecord } from '../../api/types';
import { formatTime } from '../../format';
import { routes } from '../../routes';
import { CopyLink } from '../CopyLink';
import { Text } from '../Text';
import { RecordBody, type RecordBodyProps } from './RecordBodies';

export interface RecordRowProps {
  record: WireRecord;
  seqs: number[];
  result?: WireRecord;
  sessionId: string;
  highlighted: boolean;
  position: number;
  total: number;
  riskOf?: RecordBodyProps['riskOf'];
}

export const RecordRow = memo(function RecordRow({ record, seqs, result, sessionId, highlighted, position, total, riskOf }: RecordRowProps) {
  const label = seqs.length > 1 ? `records ${seqs[0]}–${seqs[seqs.length - 1]}` : `record ${record.seq}`;
  return (
    <article
      id={`rec-${record.seq}`}
      className={`record record-${/^[a-z_]+$/.test(record.type) ? record.type : 'unknown'}${highlighted ? ' record-highlight' : ''}`}
      aria-posinset={position}
      aria-setsize={total}
      aria-label={label}
      aria-current={highlighted ? 'location' : undefined}
      tabIndex={-1}
      data-seq={record.seq}
    >
      <header className="record-meta">
        <span className="record-seq">#{record.seq}</span>
        <time dateTime={record.ts} title={record.ts}>
          {formatTime(record.ts)}
        </time>
        <span className="record-actor">
          <Text value={record.actor} />
        </span>
        <CopyLink to={routes.session(sessionId, { seq: record.seq })} ariaLabel={`Copy link to ${label}`} />
      </header>
      <RecordBody record={record} {...(result ? { result } : {})} {...(riskOf ? { riskOf } : {})} />
    </article>
  );
});
