import type { ReactNode } from 'react';

import { Text } from '../Text';

export const MODEL_BADGE_TEXT = 'Written by the model. Untrusted. Verify against live state.';

export function ModelBadge({ note }: { note?: string }) {
  return (
    <span className="model-badge" role="note" title={MODEL_BADGE_TEXT} aria-label={MODEL_BADGE_TEXT}>
      <span aria-hidden="true">Model-generated</span>
      {note ? <span className="model-badge-note"> {note}</span> : null}
    </span>
  );
}

export function ModelGenerated({ children, note, className }: { children: ReactNode; note?: string; className?: string }) {
  return (
    <div className={['model-field', className].filter(Boolean).join(' ')} data-model-generated="true">
      <ModelBadge {...(note ? { note } : {})} />
      {children}
    </div>
  );
}

export function ModelText({ value, block = true, note }: { value: string; block?: boolean; note?: string }) {
  return (
    <ModelGenerated {...(note ? { note } : {})}>
      <Text value={value} block={block} />
    </ModelGenerated>
  );
}
