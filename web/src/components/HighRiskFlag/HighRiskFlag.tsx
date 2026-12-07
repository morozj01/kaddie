import { Text } from '../Text';

function DangerIcon() {
  return (
    <svg className="danger-icon" viewBox="0 0 16 16" width="16" height="16" aria-hidden="true" focusable="false">
      <path d="M8 1 15.5 14.5H.5Z" />
      <path className="danger-mark" d="M8 6v4M8 11.6v1.2" />
    </svg>
  );
}

export interface HighRiskFlagProps {
  reasons?: string[];
  banner?: boolean;
}

export function HighRiskFlag({ reasons = [], banner = false }: HighRiskFlagProps) {
  const body = (
    <>
      <span className="high-risk-label">
        <DangerIcon />
        <strong>High risk</strong>
      </span>
      {reasons.length > 0 ? (
        <ul className="high-risk-reasons">
          {reasons.map((r, i) => (
            <li key={i}>
              <Text value={r} />
            </li>
          ))}
        </ul>
      ) : null}
    </>
  );
  return banner ? (
    <div className="high-risk high-risk-banner" role="alert">
      {body}
    </div>
  ) : (
    <span className="high-risk high-risk-inline">{body}</span>
  );
}
