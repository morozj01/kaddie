import { PermissionError } from '../../api/errors';
import { CopyButton } from '../CopyLink';
import { Text } from '../Text';

export interface MissingPermission {
  verb: string;
  resource: string;
  namespace?: string;
}

const SAFE = /^[A-Za-z0-9._/@%+=:-]+$/;

export function shellQuote(s: string): string {
  return SAFE.test(s) ? s : `'${s.replaceAll("'", `'\\''`)}'`;
}

export function canIAsk(p: MissingPermission): string {
  const ns = p.namespace ? ` -n ${shellQuote(p.namespace)}` : '';
  return `kubectl auth can-i ${shellQuote(p.verb)} ${shellQuote(p.resource)}${ns}`;
}

export function missingPermissionText(p: MissingPermission, prefix = 'You lack'): string {
  return `${prefix} ${p.verb} on ${p.resource} ${p.namespace ? `in ${p.namespace}` : 'at cluster scope'}`;
}

export function Forbidden(props: MissingPermission | { error: PermissionError }) {
  const p: MissingPermission = 'error' in props ? props.error : props;
  const line = canIAsk(p);
  return (
    <div className="notice notice-forbidden" role="alert">
      <p>
        <strong>
          <Text value={missingPermissionText(p)} />
        </strong>
      </p>
      <p>To check it yourself:</p>
      <p className="can-i">
        <code>
          <Text value={line} />
        </code>{' '}
        <CopyButton text={line} label="Copy command" />
      </p>
    </div>
  );
}
