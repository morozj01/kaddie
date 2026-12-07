import { useEffect, useRef, useState } from 'react';

export interface CopyButtonProps {
  text: string;
  label: string;
  ariaLabel?: string;
  className?: string;
}

export function CopyButton({ text, label, ariaLabel, className }: CopyButtonProps) {
  const [state, setState] = useState<'idle' | 'copied' | 'manual'>('idle');
  const manual = useRef<HTMLInputElement>(null);
  useEffect(() => {
    if (state === 'manual') manual.current?.select();
  }, [state]);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setState('copied');
    } catch {
      setState('manual');
    }
  };
  return (
    <span className={['copy', className].filter(Boolean).join(' ')}>
      <button type="button" className="copy-button" aria-label={ariaLabel ?? label} onClick={() => void copy()}>
        {label}
      </button>
      <span className="copy-status" role="status">
        {state === 'copied' ? 'Copied' : ''}
      </span>
      {state === 'manual' ? (
        <input
          className="copy-manual"
          readOnly
          value={text}
          aria-label={`${label}: select and copy`}
          ref={manual}
          onFocus={(e) => e.currentTarget.select()}
        />
      ) : null}
    </span>
  );
}
