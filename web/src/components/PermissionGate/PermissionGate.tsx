import { useId, type ReactNode } from 'react';

import type { AccessCheck } from '../../api/k8s';
import { missingPermissionText } from '../Forbidden';
import { Text } from '../Text';
import { useAccess } from './access';

export interface GateState {
  status: 'checking' | 'allowed' | 'denied' | 'unknown' | 'blocked';
  disabled: boolean;
  describedBy: string | undefined;
  reason: string | undefined;
}

export interface PermissionGateProps {
  check: AccessCheck;
  blockedBy?: string;
  children: (gate: GateState) => ReactNode;
}

export function permissionOf(c: AccessCheck) {
  const base = c.group ? `${c.resource}.${c.group}` : c.resource;
  return { verb: c.verb, resource: c.subresource ? `${base}/${c.subresource}` : base, namespace: c.namespace ?? '' };
}

export function PermissionGate({ check, blockedBy, children }: PermissionGateProps) {
  const access = useAccess(blockedBy ? null : check);
  const id = useId();
  let gate: GateState;
  if (blockedBy) {
    gate = { status: 'blocked', disabled: true, describedBy: id, reason: blockedBy };
  } else if (access.status === 'allowed') {
    gate = { status: 'allowed', disabled: false, describedBy: undefined, reason: undefined };
  } else if (access.status === 'checking') {
    gate = { status: 'checking', disabled: true, describedBy: id, reason: 'Checking your permission…' };
  } else if (access.status === 'denied') {
    gate = {
      status: 'denied',
      disabled: true,
      describedBy: id,
      reason: missingPermissionText(permissionOf(check), 'Requires'),
    };
  } else {
    gate = {
      status: 'unknown',
      disabled: true,
      describedBy: id,
      reason: `Couldn't confirm you may do this (${access.error}). ${missingPermissionText(permissionOf(check), 'Requires')}`,
    };
  }
  return (
    <>
      {children(gate)}
      {gate.reason ? (
        <span id={id} className="gate-reason">
          <Text value={gate.reason} />
        </span>
      ) : null}
    </>
  );
}

export interface GatedButtonProps extends Omit<PermissionGateProps, 'children'> {
  onClick: () => void;
  children: ReactNode;
  className?: string;
}

export function GatedButton({ check, blockedBy, onClick, children, className }: GatedButtonProps) {
  return (
    <PermissionGate check={check} {...(blockedBy ? { blockedBy } : {})}>
      {(g) => (
        <button type="button" className={className} disabled={g.disabled} aria-describedby={g.describedBy} onClick={onClick}>
          {children}
        </button>
      )}
    </PermissionGate>
  );
}
