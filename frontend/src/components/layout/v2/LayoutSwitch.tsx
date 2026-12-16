import { lazy, Suspense, useRef } from 'react';
import { LayoutLoading } from './LayoutLoading';
import { useConfigLoading, useIsAdminHost } from '../../../hooks/useDeploymentMode';

const StudioShell = lazy(() => import('./StudioShell').then((m) => ({ default: m.StudioShell })));
const AdminShell = lazy(() => import('./AdminShell').then((m) => ({ default: m.AdminShell })));

// Loading counts only until the config is first known: a failed request is retried when the layout mounts, and that
// retry must not swap the layout for the loader again.
function useLayoutLoading(): boolean {
  const isLoading = useConfigLoading();
  const settled = useRef(false);
  if (!isLoading) settled.current = true;
  return isLoading && !settled.current;
}

// The signed-in layout: the operator console on its own host, the customer console elsewhere. While the server has not
// answered a neutral loader shows, so the wrong shell never mounts first; if the request fails the customer console shows.
export function PlatformLayoutSwitch() {
  const loading = useLayoutLoading();
  const onAdminHost = useIsAdminHost();
  if (loading) return <LayoutLoading />;
  return <Suspense fallback={<LayoutLoading />}>{onAdminHost ? <AdminShell /> : <StudioShell />}</Suspense>;
}
