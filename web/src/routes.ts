declare const appRouteBrand: unique symbol;
export type AppRoute = string & { readonly [appRouteBrand]: true };

const route = (path: string): AppRoute => path as AppRoute;
const seg = (s: string) => encodeURIComponent(s);

function withQuery(path: string, params: Record<string, string | number | undefined>): AppRoute {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v !== undefined && v !== '') q.set(k, String(v));
  }
  const s = q.toString();
  return route(s ? `${path}?${s}` : path);
}

export const SESSION_FILTER_KEYS = [
  'source',
  'trigger',
  'triggerInstance',
  'requestedBy',
  'namespace',
  'object',
  'proposal',
  'from',
  'to',
] as const;
export type SessionFilterKey = (typeof SESSION_FILTER_KEYS)[number];
export type SessionFilters = Partial<Record<SessionFilterKey, string>>;

export function parseSessionFilters(search: URLSearchParams): SessionFilters {
  const out: SessionFilters = {};
  for (const k of SESSION_FILTER_KEYS) {
    const v = search.get(k);
    if (v) out[k] = v;
  }
  return out;
}

export interface ResourceRouteRef {
  group: string;
  version: string;
  resource: string;
  namespace: string;
  name: string;
}

export const routes = {
  home: () => route('/'),
  sessions: (filters: SessionFilters = {}) => withQuery('/sessions', filters),
  session: (id: string, opts: { seq?: number; run?: string } = {}) =>
    withQuery(`/sessions/${seg(id)}`, { seq: opts.seq, run: opts.run }),
  proposals: (filters: Record<string, string> = {}) => withQuery('/proposals', filters),
  proposal: (name: string) => route(`/proposals/${seg(name)}`),
  triggers: () => route('/triggers'),
  trigger: (name: string, tab?: string) => withQuery(`/triggers/${seg(name)}`, { tab }),
  resource: (r: ResourceRouteRef) =>
    route(
      `/resources/${seg(r.group || 'core')}/${seg(r.version || '_')}/${seg(r.resource)}/${seg(r.namespace || '_')}/${seg(r.name)}`,
    ),
  timeline: () => route('/timeline'),
  recurrence: () => route('/recurrence'),
  policy: () => route('/policy'),
  policyProtection: (name: string) => route(`/policy/${seg(name)}`),
  policySimulate: () => route('/policy/simulate'),
  scope: () => route('/scope'),
  system: () => route('/system'),
  runbook: () => route('/system/runbook'),
};

export const CALLBACK_PATH = '/auth/callback';

export function safeReturnTo(value: string | null | undefined): string {
  if (!value || !value.startsWith('/') || value.startsWith('//') || value.startsWith('/\\')) return '/';
  if (value === CALLBACK_PATH || value.startsWith(`${CALLBACK_PATH}?`)) return '/';
  return value;
}
