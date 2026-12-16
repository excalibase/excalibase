import { lazy, Suspense } from 'react';
import { Navigate } from 'react-router-dom';
import { useIsAdminHost } from '../hooks/useDeploymentMode';
import { LayoutLoading } from '../components/layout/v2/LayoutLoading';

const HomePage = lazy(() => import('./home/HomePage').then((m) => ({ default: m.HomePage })));

// Home. The operator console's host has no customer Home.
export function DashboardPage() {
  const onAdminHost = useIsAdminHost();
  if (onAdminHost) return <Navigate to="/admin" replace />;
  return <Suspense fallback={<LayoutLoading />}><HomePage /></Suspense>;
}
