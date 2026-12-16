import { useEffect, useState } from 'react';
import { Link } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { getTwoStepStatus } from '../../api/studioMfa';
import { Badge } from '../../components/ui/v2/Badge';
import { Enroll, RecoveryCodes } from '../../components/account/TwoStepSetup';
import { DeleteAccountSection } from '../../components/account/DeleteAccountSection';
import { RecoveryCodesSection } from '../../components/account/RecoveryCodesSection';
import { SessionsSection } from '../../components/account/SessionsSection';
import { Section } from '../usage/UsageParts';
import { ChangeEmailForm } from './ChangeEmailForm';
import { ChangePasswordForm } from './ChangePasswordForm';
import { DisableTwoStep } from './DisableTwoStep';
import { MailButton, resetAction, verifyAction } from './MailButton';
import { UndoReview } from './UndoReview';

type View =
  | { readonly kind: 'loading' }
  | { readonly kind: 'failed' }
  | { readonly kind: 'off' }
  | { readonly kind: 'on'; readonly codesLeft: number }
  | { readonly kind: 'codes'; readonly codes: readonly string[] };

// Whether two-step is on, once known: the password and address forms ask for a code only then.
function twoStepKnown(view: View): boolean | null {
  if (view.kind === 'off') return false;
  if (view.kind === 'on' || view.kind === 'codes') return true;
  return null;
}

export interface AccountProfile {
  readonly email: string;
  // Null while the server has not said.
  readonly verified: boolean | null;
}

interface CredentialsProps {
  // Null while the two-step status is unknown: the forms need it to ask for the right proof, so they wait for it.
  readonly twoStepOn: boolean | null;
  readonly failed: boolean;
  readonly profile?: AccountProfile;
}

function ResetLink({ profile }: { readonly profile?: AccountProfile }) {
  if (!profile) return <p className="text-text-secondary">Forgot it, or never set one? <Link to="/forgot-password" className="text-purple-400 hover:underline">Get a reset link</Link> by email.</p>;
  return (
    <>
      <p className="text-text-secondary">Forgot it, or never set one? We email a link to {profile.email}.</p>
      <MailButton label="Email me a reset link" action={resetAction(profile.email)} />
    </>
  );
}

function Credentials({ twoStepOn, failed, profile }: CredentialsProps) {
  return (
    <>
      <Section title="Email">
        {profile?.verified !== null && profile && <Badge tone={profile.verified ? 'ok' : 'warn'}>{profile.verified ? 'Verified' : 'Not verified'}</Badge>}
        {profile?.verified === false && <MailButton label="Send verification email" action={verifyAction} />}
        {twoStepOn !== null && <ChangeEmailForm twoStepOn={twoStepOn} />}
      </Section>
      <Section title="Password">
        {twoStepOn !== null && <ChangePasswordForm twoStepOn={twoStepOn} />}
        {failed && <p role="alert" className="text-bad-text">Could not load your sign-in settings, so the password and address cannot be changed here right now.</p>}
        <ResetLink profile={profile} />
      </Section>
    </>
  );
}

// Everything of the person's sign-in security: undo review, address and password, two-step sign-in with its recovery
// codes, the sessions, and deleting the account. One body for /account and /account/security.
export function AccountSections({ profile }: { readonly profile?: AccountProfile }) {
  const [view, setView] = useState<View>({ kind: 'loading' });
  const twoStepOn = twoStepKnown(view);
  useEffect(() => {
    let cancelled = false;
    getTwoStepStatus()
      .then((status) => { if (!cancelled) setView(status.enabled ? { kind: 'on', codesLeft: status.recoveryCodesLeft ?? 0 } : { kind: 'off' }); })
      .catch(() => { if (!cancelled) setView({ kind: 'failed' }); });
    return () => { cancelled = true; };
  }, []);

  return (
    <>
      <UndoReview />
      {(twoStepOn !== null || profile) && <Credentials twoStepOn={twoStepOn} failed={view.kind === 'failed' && Boolean(profile)} profile={profile} />}
      <Section title="Two-step sign-in">
        {view.kind === 'loading' && <Loader2 className="w-4 h-4 animate-spin" aria-label="Loading" />}
        {view.kind === 'failed' && <p role="alert" className="text-bad-text">Could not read your two-step sign-in status.</p>}
        {view.kind === 'off' && <Enroll onConfirmed={(codes) => setView({ kind: 'codes', codes })} />}
        {view.kind === 'codes' && <RecoveryCodes codes={view.codes} onDone={() => setView({ kind: 'on', codesLeft: view.codes.length })} />}
        {view.kind === 'on' && <DisableTwoStep onDisabled={() => setView({ kind: 'off' })} />}
      </Section>
      {view.kind === 'on' && (
        <Section title="Recovery codes">
          <RecoveryCodesSection left={view.codesLeft} />
        </Section>
      )}
      <Section title="Sessions">
        <SessionsSection />
      </Section>
      <DeleteAccountSection twoStepOn={view.kind === 'on' || view.kind === 'codes'} />
    </>
  );
}
