import { Fragment } from 'react';

import { CopyButton } from '../../components/CopyLink';
import { Text } from '../../components/Text';
import runbookSource from '../../runbook.md?raw';

type Block = { kind: 'h1' | 'h2' | 'p'; text: string } | { kind: 'code'; text: string };

export function parseRunbook(src: string): Block[] {
  const out: Block[] = [];
  const lines = src.split('\n');
  let para: string[] = [];
  const flush = () => {
    if (para.length) out.push({ kind: 'p', text: para.join(' ') });
    para = [];
  };
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i] ?? '';
    if (line.startsWith('```')) {
      flush();
      const code: string[] = [];
      for (i++; i < lines.length && !(lines[i] ?? '').startsWith('```'); i++) code.push(lines[i] ?? '');
      out.push({ kind: 'code', text: code.join('\n') });
    } else if (line.startsWith('## ')) {
      flush();
      out.push({ kind: 'h2', text: line.slice(3) });
    } else if (line.startsWith('# ')) {
      flush();
      out.push({ kind: 'h1', text: line.slice(2) });
    } else if (line.trim() === '') flush();
    else para.push(line.trim());
  }
  flush();
  return out;
}

export function Runbook() {
  const blocks = parseRunbook(runbookSource);
  return (
    <div className="view runbook">
      {blocks.map((b, i) => (
        <Fragment key={i}>
          {b.kind === 'h1' ? (
            <h1>
              <Text value={b.text} />
            </h1>
          ) : b.kind === 'h2' ? (
            <h2>
              <Text value={b.text} />
            </h2>
          ) : b.kind === 'p' ? (
            <p>
              <Text value={b.text} />
            </p>
          ) : (
            <div className="runbook-code">
              <Text value={b.text} block />
              <CopyButton text={b.text} label="Copy command" ariaLabel={`Copy command ${i}`} />
            </div>
          )}
        </Fragment>
      ))}
    </div>
  );
}
