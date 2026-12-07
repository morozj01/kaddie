import { createContext, useContext, useEffect, useId, useState, type ReactNode } from 'react';

export const ExpandAllContext = createContext(false);

export function Disclosure({ label, children }: { label: string; children: ReactNode }) {
  const expandAll = useContext(ExpandAllContext);
  const [open, setOpen] = useState(expandAll);
  const id = useId();
  useEffect(() => setOpen(expandAll), [expandAll]);
  return (
    <div className="disclosure">
      <button type="button" aria-expanded={open} aria-controls={id} onClick={() => setOpen(!open)}>
        {open ? 'Hide' : 'Show'} {label}
      </button>
      {open ? (
        <div id={id} className="disclosure-body">
          {children}
        </div>
      ) : null}
    </div>
  );
}
