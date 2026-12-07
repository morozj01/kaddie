import { ApiError } from '../../api/errors';
import type { K8sApi, SreConfig } from '../../api/k8s';

export type ConfigState =
  | { status: 'loading' }
  | { status: 'ready'; config: SreConfig }
  | { status: 'missing' }
  | { status: 'unreadable'; error: ApiError };

export async function readConfig(k8s: K8sApi): Promise<ConfigState> {
  try {
    return { status: 'ready', config: await k8s.getSreConfig() };
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return { status: 'missing' };
    return { status: 'unreadable', error: e instanceof ApiError ? e : new ApiError(0, 'Unknown', 'the read failed') };
  }
}

export const SRECONFIG_CHECK = { verb: 'patch', group: 'kaddie.org', resource: 'sreconfigs', name: 'default' } as const;
