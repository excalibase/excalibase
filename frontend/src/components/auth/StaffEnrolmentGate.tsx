import { useEffect, useRef, useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { ShieldCheck } from 'lucide-react';
import { Button } from '../Button';
import { Enroll, RecoveryCodes } from '../account/TwoStepSetup';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';
import { useSecondStepGate } from '../../stores/second-step-gate';

// Set-up may finish in another tab; this one asks again when it is focused and now and then.
const RECHECK_INTERVAL_MS = 15_000;

// Platform staff must have two-step sign-in on (EXC-990). Until it is, the server refuses everything else,
// so this page is all Studio shows: set it up, save the recovery codes, then Studio opens.
export function StaffEnrolmentGate() {
  const [codes, setCodes] = useState<readonly string[] | null>(null);
  // Read when a re-check answers, so codes shown in this tab are never closed before they are saved.
  const showingCodes = useRef(false);
  // From submit until the codes show: the server already counts the account as enrolled.
  const confirming = useRef(false);
  const setRequired = useSecondStepGate((s) => s.setRequired);
  const logout = useAuthStore((s) => s.logout);
  const navigate = useNavigate();

  useEffect(() => {
    let cancelled = false;
    const recheck = () => {
      if (showingCodes.current || confirming.current) return;
      api.get<{ mfaEnrollmentRequired?: boolean }>('/auth/me')
        .then((response) => {
          if (!cancelled && !showingCodes.current && !confirming.current && response.data?.mfaEnrollmentRequired !== true) setRequired(false);
        })
        .catch(() => undefined);
    };
    window.addEventListener('focus', recheck);
    const timer = window.setInterval(recheck, RECHECK_INTERVAL_MS);
    return () => {
      cancelled = true;
      window.removeEventListener('focus', recheck);
      window.clearInterval(timer);
    };
  }, [setRequired]);

  const showCodes = (confirmed: readonly string[]) => {
    showingCodes.current = true;
    setCodes(confirmed);
  };

  const signOut = async () => {
    await logout();
    setRequired(false);
    navigate('/login', { replace: true });
  };

  return (
    <div className="mx-auto max-w-xl space-y-4 p-6" data-testid="staff-enrolment-gate">
      <h1 className="flex items-center gap-2 text-xl font-semibold text-text-primary">
        <ShieldCheck className="w-5 h-5" aria-hidden="true" /> Turn on two-step sign-in to continue
      </h1>
      <p className="text-text-secondary">
        Platform staff accounts need two-step sign-in. Until it is on, the admin console and the rest of Studio stay closed for this account.
      </p>
      {codes
        ? <RecoveryCodes codes={codes} onDone={() => setRequired(false)} />
        : <Enroll onConfirmed={showCodes} onConfirming={(inFlight) => { confirming.current = inFlight; }} />}
      <Button type="button" variant="secondary" onClick={() => void signOut()}>Sign out</Button>
    </div>
  );
}
