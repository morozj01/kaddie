import { Link } from 'react-router-dom';

import { Text } from '../Text';
import { objectLabel, objectRoute, type ObjectRefFields } from './resource';

export interface ObjectRefProps extends ObjectRefFields {
  state?: 'unknown' | 'no-access' | 'not-found';
}

export function ObjectRef({ state = 'unknown', ...fields }: ObjectRefProps) {
  const label = <Text value={objectLabel(fields)} />;
  if (state === 'no-access') {
    return (
      <span className="object-ref object-ref-label">
        {label} <span className="object-ref-state">(no access)</span>
      </span>
    );
  }
  if (state === 'not-found') {
    return (
      <span className="object-ref object-ref-label">
        {label} <span className="object-ref-state">(not found)</span>
      </span>
    );
  }
  return (
    <Link className="object-ref" to={objectRoute(fields)}>
      {label}
    </Link>
  );
}
