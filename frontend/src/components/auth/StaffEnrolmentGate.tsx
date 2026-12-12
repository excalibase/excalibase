import { useState } from 'react';
import { useNavigate } from 'react-router-dom';
import { ShieldCheck } from 'lucide-react';
import { Button } from '../Button';
import { Enroll, RecoveryCodes } from '../account/TwoStepSetup';
import { useAuthStore } from '../../stores/auth-store';
import { useSecondStepGate } from '../../stores/second-step-gate';

// Platform staff must have two-step sign-in on (EXC-990). Until it is, the server refuses everything else,
// so this page is all Studio shows: set it up, save the recovery codes, then Studio opens.
export function StaffEnrolmentGate() {
  const [codes, setCodes] = useState<readonly string[] | null>(null);
  const setRequired = useSecondStepGate((s) => s.setRequired);
  const logout = useAuthStore((s) => s.logout);
  const navigate = useNavigate();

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
        : <Enroll onConfirmed={setCodes} />}
      <Button type="button" variant="secondary" onClick={() => void signOut()}>Sign out</Button>
    </div>
  );
}
