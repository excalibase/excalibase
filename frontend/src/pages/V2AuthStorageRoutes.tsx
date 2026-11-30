import { lazy, Suspense } from 'react';
import { useStudioV2 } from '../hooks/useDeploymentMode';
import { AuthUsersPage } from './AuthUsersPage';
import { AuthSessionsPage } from './AuthSessionsPage';
import { StoragePage } from './StoragePage';

const AuthUsersV2 = lazy(() => import('../components/auth/v2/AuthUsersV2').then((m) => ({ default: m.AuthUsersV2 })));
const AuthSessionsV2 = lazy(() => import('../components/auth/v2/AuthSessionsV2').then((m) => ({ default: m.AuthSessionsV2 })));
const StorageV2 = lazy(() => import('../components/storage/v2/StorageV2').then((m) => ({ default: m.StorageV2 })));

// Pages with a Studio v2 version: the flag picks which one the route shows.
export function AuthUsersRoute() {
  const { enabled } = useStudioV2();
  return enabled ? <Suspense fallback={null}><AuthUsersV2 /></Suspense> : <AuthUsersPage />;
}

export function AuthSessionsRoute() {
  const { enabled } = useStudioV2();
  return enabled ? <Suspense fallback={null}><AuthSessionsV2 /></Suspense> : <AuthSessionsPage />;
}

export function StorageRoute() {
  const { enabled } = useStudioV2();
  return enabled ? <Suspense fallback={null}><StorageV2 /></Suspense> : <StoragePage />;
}
