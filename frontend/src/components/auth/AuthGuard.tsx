import { useEffect } from 'react';
import { Navigate, Outlet } from 'react-router-dom';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';
import { useSecondStepGate } from '../../stores/second-step-gate';
import { StaffEnrolmentGate } from './StaffEnrolmentGate';

// A customer account has no platform role, so the server never holds it at two-step set-up.
const CUSTOMER_ROLE = 'user';

export function AuthGuard() {
  const isAuthenticated = useAuthStore((s) => s.isAuthenticated);
  const role = useAuthStore((s) => s.user?.role);
  const held = useSecondStepGate((s) => s.required);
  const setHeld = useSecondStepGate((s) => s.setRequired);

  // Staff learn at once whether they are held, instead of from the first refused call.
  useEffect(() => {
    if (!isAuthenticated || !role || role === CUSTOMER_ROLE) return;
    let cancelled = false;
    api.get<{ mfaEnrollmentRequired?: boolean }>('/auth/me')
      .then((response) => { if (!cancelled && response.data?.mfaEnrollmentRequired === true) setHeld(true); })
      .catch(() => undefined);
    return () => { cancelled = true; };
  }, [isAuthenticated, role, setHeld]);

  if (!isAuthenticated) {
    return <Navigate to="/login" replace />;
  }
  if (held) {
    return <StaffEnrolmentGate />;
  }
  return <Outlet />;
}
