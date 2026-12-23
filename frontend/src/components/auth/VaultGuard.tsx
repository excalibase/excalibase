import { useEffect, useRef } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { Navigate, Outlet, useLocation } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { useVaultStatus } from '../../hooks/useVault';
import { useSetupStatus } from '../../hooks/useSetup';
import { useAuthStore } from '../../stores/auth-store';
import { useUnsavedVaultKeys } from '../../stores/unsaved-vault-keys';

// Signed out the server answers /config and /vault/status with only what the sign-in pages need, so a sign-in asks again.
function useRefreshOnSignInChange() {
  const queryClient = useQueryClient();
  const signedIn = useAuthStore((s) => s.isAuthenticated);
  const previous = useRef(signedIn);
  useEffect(() => {
    if (previous.current === signedIn) return;
    previous.current = signedIn;
    void queryClient.invalidateQueries({ queryKey: ['config'] });
    void queryClient.invalidateQueries({ queryKey: ['vault', 'status'] });
  }, [signedIn, queryClient]);
}

/**
 * Gates the entire app on first-run state. Redirects to /setup until all
 * three conditions are met:
 *   1. vault initialized
 *   2. vault unsealed
 *   3. at least one platform_admin user exists
 *
 * The /setup route itself is excluded from the gate so the user can
 * complete the wizard. Mirrors HashiCorp Vault's init → unseal → ready
 * flow, extended with admin-creation as the final step.
 */
export function VaultGuard() {
  useRefreshOnSignInChange();
  const vaultStatus = useVaultStatus();
  const setupStatus = useSetupStatus();
  const { data: vault, isLoading: vaultLoading } = vaultStatus;
  const { data: setup, isLoading: setupLoading } = setupStatus;
  const location = useLocation();
  const unsavedKeys = useUnsavedVaultKeys((s) => s.keys !== null);

  // Unsaved unseal keys win over everything the server says: they cannot be shown again.
  if (unsavedKeys) {
    return location.pathname === '/setup' ? <Outlet /> : <Navigate to="/setup" replace />;
  }

  if ((vaultStatus.isError && !vault) || (setupStatus.isError && !setup)) {
    return (
      <div className="min-h-screen flex flex-col items-center justify-center gap-3 bg-bg-primary text-center px-6">
        <p className="text-text-primary">Could not reach the platform. Check your connection and try again.</p>
        {/* A refetch puts the spinner back (the query is pending again), so there is no second click to guard against. */}
        <button
          type="button"
          className="px-3 py-1.5 rounded bg-purple-500 text-white"
          onClick={() => {
            void vaultStatus.refetch();
            void setupStatus.refetch();
          }}
        >
          Try again
        </button>
      </div>
    );
  }

  if (vaultLoading || setupLoading || !vault || !setup) {
    return (
      <div className="min-h-screen flex items-center justify-center bg-bg-primary">
        <Loader2 className="w-6 h-6 animate-spin text-purple-400" />
      </div>
    );
  }

  const needsSetup = !vault.initialized || vault.sealed || !setup.hasAdmin;
  const onSetupRoute = location.pathname === '/setup';

  if (needsSetup && !onSetupRoute) {
    return <Navigate to="/setup" replace />;
  }
  if (!needsSetup && onSetupRoute) {
    return <Navigate to="/" replace />;
  }

  return <Outlet />;
}
