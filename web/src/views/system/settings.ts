import { parse, stringify } from 'yaml';

import type { FieldChange } from '../../api/exec';
import type { SreConfig } from '../../api/k8s';

export const SETTINGS_KEYS = ['api', 'repositories'] as const;
export const KILL_SWITCH_KEYS = ['mode', 'reason', 'changedBy', 'triggersPaused'] as const;

type Plain = Record<string, unknown>;
const isPlain = (v: unknown): v is Plain => typeof v === 'object' && v !== null && !Array.isArray(v);

export function settingsOf(spec: SreConfig['spec']): Plain {
  const out: Plain = {};
  const s: Plain = isPlain(spec) ? spec : {};
  for (const k of SETTINGS_KEYS) if (s[k] !== undefined) out[k] = s[k];
  return out;
}

export const toYaml = (settings: Plain): string => (Object.keys(settings).length === 0 ? '{}\n' : stringify(settings));

export type ParsedSettings = { ok: true; settings: Plain } | { ok: false; error: string };

export function parseSettings(text: string): ParsedSettings {
  let v: unknown;
  try {
    v = parse(text);
  } catch (e) {
    return { ok: false, error: `The YAML is not valid: ${e instanceof Error ? e.message.split('\n')[0] : 'parse error'}` };
  }
  if (v === null || v === undefined) return { ok: true, settings: {} };
  if (!isPlain(v)) return { ok: false, error: 'The settings must be a YAML mapping with the fields api and repositories.' };
  for (const k of Object.keys(v)) {
    if ((KILL_SWITCH_KEYS as readonly string[]).includes(k)) {
      return {
        ok: false,
        error: `${k} is a kill-switch field. This editor never sends mode, reason, changedBy or triggersPaused: use the controls above.`,
      };
    }
    if (!(SETTINGS_KEYS as readonly string[]).includes(k)) {
      return { ok: false, error: `${k} is not a settings field. The editor changes only api and repositories.` };
    }
  }
  return { ok: true, settings: v };
}

const equal = (a: unknown, b: unknown): boolean => JSON.stringify(a) === JSON.stringify(b);

/** RFC 7386 merge patch that turns `before` into `after`: removed keys become null, lists are replaced whole. */
export function mergeDiff(before: unknown, after: unknown): unknown {
  if (!isPlain(before) || !isPlain(after)) return after;
  const out: Plain = {};
  for (const k of Object.keys(after)) {
    if (k in before) {
      if (!equal(before[k], after[k])) out[k] = mergeDiff(before[k], after[k]);
    } else out[k] = after[k];
  }
  for (const k of Object.keys(before)) if (!(k in after)) out[k] = null;
  return out;
}

export function fieldChanges(before: unknown, after: unknown, path = ''): FieldChange[] {
  if (isPlain(before) && isPlain(after)) {
    const keys = new Set([...Object.keys(before), ...Object.keys(after)]);
    return [...keys].flatMap((k) => fieldChanges(before[k], after[k], path ? `${path}.${k}` : k));
  }
  if (equal(before, after)) return [];
  const c: FieldChange = { path: path || '(settings)', admission: false };
  if (before !== undefined) c.before = before;
  if (after !== undefined) c.after = after;
  return [c];
}
