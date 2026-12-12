import { useEffect, useState } from 'react';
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
  const isStaff = isAuthenticated && !!role && role !== CUSTOMER_ROLE;
  // Staff pages wait for the answer, so a held account never sees them flash before the gate.
  const [checked, setChecked] = useState(false);

  useEffect(() => {
    if (!isStaff) return;
    let cancelled = false;
    api.get<{ mfaEnrollmentRequired?: boolean }>('/auth/me')
      .then((response) => { if (!cancelled) setHeld(response.data?.mfaEnrollmentRequired === true); })
      // The server still refuses every call, so a failed check only skips the early gate.
      .catch(() => undefined)
      .finally(() => { if (!cancelled) setChecked(true); });
    return () => { cancelled = true; };
  }, [isStaff, setHeld]);

  if (!isAuthenticated) {
    return <Navigate to="/login" replace />;
  }
  if (held) {
    return <StaffEnrolmentGate />;
  }
  if (isStaff && !checked) {
    return (
      <div className="flex items-center justify-center h-full" data-testid="staff-check-loading">
        <div className="animate-spin rounded-full h-8 w-8 border-b-2 border-purple-500" />
      </div>
    );
  }
  return <Outlet />;
}
