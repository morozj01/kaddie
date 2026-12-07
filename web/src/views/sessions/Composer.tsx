import { useId, useRef, useState, type FormEvent, type KeyboardEvent } from 'react';
import { useNavigate } from 'react-router-dom';

import { ApiError, isApiError } from '../../api/errors';
import { MAX_MESSAGE_BYTES, type PostMessageResponse } from '../../api/types';
import { randomToken } from '../../auth/pkce';
import { ErrorNotice } from '../../components/ErrorNotice';
import { haltedReason, useSreMode } from '../../components/ModeBanner';
import { Text } from '../../components/Text';
import { formatInt, utf8Length } from '../../format';
import { routes } from '../../routes';
import { useSessionsApi } from '../../services';

export const TEMPLATES = [
  { label: 'Investigate a resource', text: 'Investigate <kind> <namespace>/<name>: ' },
  { label: 'Explain an event', text: 'Explain this event: ' },
  { label: 'What changed recently', text: 'What changed in <namespace> recently?' },
] as const;

export function investigateTemplate(ref: { kind: string; namespace?: string; name: string }): string {
  return `Investigate ${ref.kind} ${ref.namespace ? `${ref.namespace}/` : ''}${ref.name}: `;
}

function newClientRequestId(): string {
  return typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : randomToken(16);
}

type Status =
  | { kind: 'idle' }
  | { kind: 'sending' }
  | { kind: 'error'; error: ApiError }
  | { kind: 'sent'; result: PostMessageResponse };

export interface ComposerProps {
  sessionId?: string;
  runInProgress?: boolean;
  prefill?: string;
}

export function Composer({ sessionId, runInProgress = false, prefill = '' }: ComposerProps) {
  const sessions = useSessionsApi();
  const { state: mode } = useSreMode();
  const navigate = useNavigate();
  const [text, setText] = useState(prefill);
  const [status, setStatus] = useState<Status>({ kind: 'idle' });
  const pending = useRef<{ id: string; text: string } | null>(null);
  const area = useRef<HTMLTextAreaElement>(null);
  const ids = useId();

  const bytes = utf8Length(text);
  const over = bytes > MAX_MESSAGE_BYTES;
  const halted = haltedReason(mode);
  const sending = status.kind === 'sending';
  const canSend = !halted && !over && text.trim() !== '' && !sending;

  const send = async () => {
    if (!canSend) return;
    if (pending.current?.text !== text) pending.current = { id: newClientRequestId(), text };
    const { id } = pending.current;
    setStatus({ kind: 'sending' });
    try {
      if (sessionId) {
        const result = await sessions.post(sessionId, text, id);
        pending.current = null;
        setText('');
        setStatus({ kind: 'sent', result });
      } else {
        const started = await sessions.start(text, id);
        pending.current = null;
        setText('');
        setStatus({ kind: 'idle' });
        navigate(routes.session(started.sessionId));
      }
    } catch (e) {
      setStatus({ kind: 'error', error: isApiError(e) ? e : new ApiError(0, 'Unknown', 'the request failed') });
    }
  };

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    void send();
  };
  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) {
      e.preventDefault();
      void send();
    }
  };

  const insert = (snippet: string) => {
    const el = area.current;
    const start = el?.selectionStart ?? text.length;
    const end = el?.selectionEnd ?? text.length;
    const next = text.slice(0, start) + snippet + text.slice(end);
    setText(next);
    setStatus({ kind: 'idle' });
    requestAnimationFrame(() => {
      el?.focus();
      el?.setSelectionRange(start + snippet.length, start + snippet.length);
    });
  };

  const counterId = `${ids}-counter`;
  const helpId = `${ids}-help`;
  return (
    <form className="composer" onSubmit={onSubmit} aria-label={sessionId ? 'Message the agent' : 'Start a session'}>
      <label htmlFor={`${ids}-text`}>{sessionId ? 'Message to the agent' : 'Ask the agent'}</label>
      <textarea
        id={`${ids}-text`}
        ref={area}
        value={text}
        rows={4}
        disabled={halted !== null}
        aria-invalid={over}
        aria-describedby={`${counterId} ${helpId}`}
        onChange={(e) => {
          setText(e.target.value);
          if (status.kind !== 'idle') setStatus({ kind: 'idle' });
        }}
        onKeyDown={onKeyDown}
      />
      <p id={counterId} className={over ? 'counter counter-over' : 'counter'}>
        {formatInt(bytes)} / {formatInt(MAX_MESSAGE_BYTES)} bytes
      </p>
      {over ? (
        <p role="alert" className="field-error">
          This message is {formatInt(bytes)} bytes. The limit is 16 KiB ({formatInt(MAX_MESSAGE_BYTES)} bytes), and a longer message is refused, not
          shortened. Shorten it to send.
        </p>
      ) : null}
      <p id={helpId} className="muted">
        The message is sent exactly as typed. The UI adds no hidden text.
      </p>
      {halted !== null ? (
        <p role="note" className="composer-halted">
          <Text value={halted} /> Composing is off: starting or continuing sessions is refused while the system is halted. History stays
          readable.
        </p>
      ) : null}
      {runInProgress && sessionId ? (
        <p role="note">
          A run is in progress. Your message is added to the session now, and one follow-up run is queued to start when the current run
          ends.
        </p>
      ) : null}
      <div className="composer-templates" role="group" aria-label="Insert a template">
        {TEMPLATES.map((t) => (
          <button key={t.label} type="button" disabled={halted !== null} onClick={() => insert(t.text)}>
            {t.label}
          </button>
        ))}
      </div>
      <div className="composer-actions">
        <button type="submit" className="primary" disabled={!canSend}>
          {sending ? 'Sending…' : sessionId ? 'Send message' : 'Start session'}
        </button>
      </div>
      {status.kind === 'sent' ? (
        <p role="status" className="composer-sent">
          Message recorded as record #{status.result.seq}.
          {status.result.followUpPending ? ' A follow-up run is queued and starts when the current run ends.' : ''}
          {status.result.runQueued && !status.result.followUpPending ? ' A run was queued.' : ''}
        </p>
      ) : null}
      {status.kind === 'error' ? (
        <div>
          <ErrorNotice error={status.error} doing="send the message" onRetry={() => void send()} />
          <p className="muted">Your text is kept. Retrying sends this same message once, even if the first attempt arrived.</p>
        </div>
      ) : null}
    </form>
  );
}
