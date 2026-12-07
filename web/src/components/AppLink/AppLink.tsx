import type { ReactNode } from 'react';
import { Link, NavLink } from 'react-router-dom';

import type { AppRoute } from '../../routes';

export interface AppLinkProps {
  to: AppRoute;
  children: ReactNode;
  className?: string;
  nav?: boolean;
  end?: boolean;
  title?: string;
}

export function AppLink({ to, children, className, nav = false, end = false, title }: AppLinkProps) {
  if (nav) {
    return (
      <NavLink to={to} end={end} className={className} {...(title ? { title } : {})}>
        {children}
      </NavLink>
    );
  }
  return (
    <Link to={to} className={className} {...(title ? { title } : {})}>
      {children}
    </Link>
  );
}
