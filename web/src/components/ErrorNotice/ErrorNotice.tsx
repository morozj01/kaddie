import { ApiError, PermissionError } from '../../api/errors';
import { Forbidden } from '../Forbidden';
import { Text } from '../Text';

export interface ErrorNoticeProps {
  error: unknown;
  doing?: string;
  onRetry?: () => void;
}

const EXPLAIN: Record<string, string> = {
  VisibilityDenied:
    'Sessions can hold pod logs from every namespace the agent read, so you need get on pods/log in each namespace the session touched (and cluster-wide if it is marked cluster-wide) to open it.',
  Forbidden: 'Your account is not allowed to do this.',
  NotAllowed: 'kaddie-ui does not allow this request.',
  Halted: 'The system is halted: history stays readable, but starting or continuing sessions is refused.',
  QuotaExceeded: 'A rate limit or quota was reached. Try again later.',
  TooLarge: 'The request is over the size limit.',
  NotFound: 'It does not exist, or you are not allowed to see that it does.',
  AssertionRejected: 'kaddie-sessions refused kaddie-ui’s identity assertion. This is an installation problem.',
  NotLeader: 'kaddie-sessions is changing leaders. Try again in a moment.',
  NotReady: 'kaddie-sessions is still starting. Try again in a moment.',
  StoreUnavailable: 'The session store is unavailable. Try again in a moment.',
  SignInUnavailable: 'The sign-in service is unavailable.',
  NetworkError: 'kaddie-ui could not be reached.',
  BadRequest: 'kaddie-ui could not use the request as sent: a field is missing or not valid.',
  PreviewUnavailable: 'The preview could not be produced as a whole. Nothing was run. Retry runs a fresh preview.',
  UpstreamError: 'The Kubernetes API server or kaddie-ui failed while handling the request.',
  Unauthenticated: 'Your kube token was not accepted. Sign in again.',
};

export function ErrorNotice({ error, doing, onRetry }: ErrorNoticeProps) {
  if (error instanceof PermissionError) return <Forbidden error={error} />;
  const e = error instanceof ApiError ? error : null;
  const denied = e !== null && e.status === 403;
  const lead = denied
    ? `You don't have access${doing ? ` to ${doing}` : ''}.`
    : e?.status === 401
      ? 'Your sign-in has expired. Sign in again.'
      : `Could not ${doing ?? 'complete the request'}.`;
  return (
    <div className="notice notice-error" role="alert">
      <p>
        <strong>{lead}</strong>
      </p>
      {e ? (
        <>
          <p>
            Reason <code><Text value={e.code} /></code>
            {EXPLAIN[e.code] ? <>: {EXPLAIN[e.code]}</> : null}
          </p>
          {e.message ? (
            <p>
              Server message: <Text value={e.message} />
            </p>
          ) : null}
        </>
      ) : (
        <p>An unexpected error occurred.</p>
      )}
      {onRetry && !denied ? (
        <button type="button" onClick={onRetry}>
          Retry
        </button>
      ) : null}
    </div>
  );
}
