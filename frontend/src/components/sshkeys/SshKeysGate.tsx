import { Loader2 } from 'lucide-react';
import { lazy } from 'react';
import { Outlet } from 'react-router-dom';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { NotFoundPage } from '../../pages/NotFoundPage';
import { useAuthStore } from '../../stores/auth-store';

const AuthLayoutV2 = lazy(() => import('../layout/v2/AuthLayoutV2').then((m) => ({ default: m.AuthLayoutV2 })));

// With the bastion off the SSH keys page answers like any URL no page serves. Signed out, the config does
// not say whether it is on, so sign-in comes first as for every account page.
export function SshKeysGate() {
  const isAuthenticated = useAuthStore((s) => s.isAuthenticated);
  const offered = useFeatureEnabled('sshbastion');
  if (!isAuthenticated) return <Outlet />;
  if (offered.isLoading) return <Loader2 className="m-auto mt-12 h-5 w-5 animate-spin text-text-tertiary" aria-label="Loading" />;
  if (!offered.enabled) return <AuthLayoutV2><NotFoundPage /></AuthLayoutV2>;
  return <Outlet />;
}
