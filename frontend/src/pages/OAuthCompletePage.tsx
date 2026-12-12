import { useEffect } from 'react';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { api } from '../api/client';
import { useAuthStore, type AuthUser } from '../stores/auth-store';
import { SecondStepForm } from '../components/auth/SecondStepForm';
import { confirmTokenHeld, EMAIL_CHANGE_CONFIRM_PATH, forgetHeldConfirmToken } from '../api/account';

// The provider sign-in ends here with the session cookie already set; the
// account is read back through it.
export function OAuthCompletePage() {
  const navigate = useNavigate();
  const setAuth = useAuthStore((s) => s.setAuth);
  const [searchParams] = useSearchParams();
  const toOrgs = searchParams.has('joined') || searchParams.has('invite_error');
  // The provider vouched for who this is, but the account asks for a code: no session exists yet.
  const needsSecondStep = searchParams.get('mfa') === 'required';
  const home = confirmTokenHeld() ? EMAIL_CHANGE_CONFIRM_PATH : '/';
  const destination = toOrgs ? '/orgs' : home;

  useEffect(() => {
    if (needsSecondStep) return;
    let cancelled = false;
    api.get<AuthUser>('/auth/me')
      .then((res) => {
        if (cancelled) return;
        setAuth(res.data);
        // A sign-in that joined an org was for the invite, not the change of address.
        if (toOrgs) forgetHeldConfirmToken();
        navigate(destination, { replace: true });
      })
      .catch(() => { if (!cancelled) navigate('/login?oauth_error=failed', { replace: true }); });
    return () => { cancelled = true; };
  }, [navigate, setAuth, destination, needsSecondStep, toOrgs]);

  if (needsSecondStep) {
    return (
      <SecondStepForm
        mfaToken=""
        onSignedIn={({ user, outcome }) => {
          setAuth(user);
          const joined = Boolean(outcome?.joined || outcome?.invite_error);
          if (joined) forgetHeldConfirmToken();
          navigate(joined ? '/orgs' : destination, { replace: true });
        }}
      />
    );
  }

  return (
    <div className="flex items-center gap-2 text-text-secondary text-sm">
      <Loader2 className="w-4 h-4 animate-spin" /> Signing you in…
    </div>
  );
}
