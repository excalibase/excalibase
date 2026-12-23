import { useEffect } from 'react';
import { AuthHeading } from '../components/auth/v2/AuthParts';
import { LoadingRows } from '../components/project/v2/ProjectPage';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { api } from '../api/client';
import { useAuthStore, type AuthUser } from '../stores/auth-store';
import { SecondStepForm } from '../components/auth/SecondStepForm';
import { forgetHeldConfirmToken } from '../api/account';
import { afterSignInPath } from '../utils/afterSignIn';

// What the org list is told about the invite the sign-in carried.
function inviteState(joined: boolean, inviteError: string | null | undefined) {
  if (joined) return { joinedOrgId: '' };
  return inviteError ? { inviteError } : undefined;
}

// The provider sign-in ends here with the session cookie already set; the
// account is read back through it.
export function OAuthCompletePage() {
  const navigate = useNavigate();
  const setAuth = useAuthStore((s) => s.setAuth);
  const [searchParams] = useSearchParams();
  const toOrgs = searchParams.has('joined') || searchParams.has('invite_error');
  // The provider's answer names no organization, only that the invite was taken.
  const joinedByProvider = searchParams.has('joined');
  const inviteError = searchParams.get('invite_error');
  // The provider vouched for who this is, but the account asks for a code: no session exists yet.
  const needsSecondStep = searchParams.get('mfa') === 'required';
  const home = afterSignInPath();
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
        navigate(destination, { replace: true, state: inviteState(joinedByProvider, inviteError) });
      })
      .catch(() => { if (!cancelled) navigate('/login?oauth_error=failed', { replace: true }); });
    return () => { cancelled = true; };
  }, [navigate, setAuth, destination, needsSecondStep, toOrgs, joinedByProvider, inviteError]);

  if (needsSecondStep) {
    return (
      <SecondStepForm
        mfaToken=""
        onSignedIn={({ user, outcome }) => {
          setAuth(user);
          const joined = Boolean(outcome?.joined || outcome?.invite_error);
          if (joined) forgetHeldConfirmToken();
          navigate(joined ? '/orgs' : destination, { replace: true, state: inviteState(Boolean(outcome?.joined), outcome?.invite_error) });
        }}
      />
    );
  }

  return (
    <div className="space-y-4">
      <AuthHeading title="Signing you in…" />
      <LoadingRows label="Signing you in" />
    </div>
  );
}
