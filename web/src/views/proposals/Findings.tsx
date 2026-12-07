import type { Finding } from '../../api/exec';
import { AppLink } from '../../components/AppLink';
import { HighRiskFlag } from '../../components/HighRiskFlag';
import { Text } from '../../components/Text';
import { routes } from '../../routes';

export const where = (f: Finding): string => (f.request >= 0 ? `Request ${f.request + 1}` : 'The proposal as a whole');

export function FindingList({ findings }: { findings: Finding[] }) {
  return (
    <ul className="findings">
      {findings.map((f, i) => (
        <li key={i} className="finding">
          <HighRiskFlag reasons={[f.explanation]} />
          <p className="finding-meta">
            {where(f)}. Protection <code>{f.reason}</code>
            {f.field ? (
              <>
                , rule field <code><Text value={f.field} /></code>
              </>
            ) : null}
            {f.changed ? (
              <>
                , changed field <code><Text value={f.changed} /></code>
              </>
            ) : null}
            {f.source === 'Admission' ? ', found after a mutating admission webhook changed the object' : ''}
            {'. '}
            <AppLink to={routes.policyProtection(f.reason)}>Policy viewer</AppLink>
          </p>
        </li>
      ))}
    </ul>
  );
}
