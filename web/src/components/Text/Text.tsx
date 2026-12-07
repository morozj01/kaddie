import { memo, useMemo } from 'react';

import { segments } from './escape';

export interface TextProps {
  value: string;
  block?: boolean;
  className?: string;
}

export const Text = memo(function Text({ value, block = false, className }: TextProps) {
  const parts = useMemo(() => segments(value), [value]);
  const cls = ['text', block ? 'text-block' : 'text-inline', className].filter(Boolean).join(' ');
  const children =
    parts.length === 0 ? (
      <span className="text-empty">(empty)</span>
    ) : (
      parts.map((p, i) =>
        p.escape ? (
          <span key={i} className="text-escape" title="Shown as an escape: this character is not displayed or applied">
            {p.text}
          </span>
        ) : (
          p.text
        ),
      )
    );
  return block ? <pre className={cls}>{children}</pre> : <span className={cls}>{children}</span>;
});
