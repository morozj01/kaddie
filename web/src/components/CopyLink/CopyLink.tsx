import type { AppRoute } from '../../routes';
import { CopyButton } from './CopyButton';

export function CopyLink({
  to,
  label = 'Copy link',
  ariaLabel,
  className,
}: {
  to: AppRoute;
  label?: string;
  ariaLabel?: string;
  className?: string;
}) {
  return (
    <CopyButton
      text={`${window.location.origin}${to}`}
      label={label}
      {...(ariaLabel ? { ariaLabel } : {})}
      {...(className ? { className } : {})}
    />
  );
}
