import { Link } from 'react-router-dom';
import { KeyRound, Terminal } from 'lucide-react';
import { useMe } from '../api/account';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { useFeatureEnabled } from '../hooks/useDeploymentMode';
import { useAuthStore } from '../stores/auth-store';
import { PageHeader } from '../components/ui/v2/PageParts';
import { Section } from './usage/UsageParts';
import { AccountSections } from './account/AccountSections';

// The person's own account: who they are, then everything of their sign-in. The old Account security
// page is the same body, so a link to either lands on these sections. The password and the address change here
// after the password is typed again (EXC-988); the emailed reset link stays for a forgotten password.
export function AccountPage() {
  useDocumentTitle('Account');
  const stored = useAuthStore((s) => s.user);
  const me = useMe();
  const sshOffered = useFeatureEnabled('sshbastion').enabled;
  const profile = me.data ?? stored;
  const verified = me.data === undefined ? null : Boolean(me.data.emailVerifiedAt);
  return (
    <div className="w-full max-w-[900px] space-y-4" data-testid="account-page">
      <PageHeader title="Account" description={`${profile?.username ?? 'You'} · your sign-in, separate from any organization`} />
      {profile && (
        <Section title="Profile">
          <div className="flex flex-wrap gap-3">
            <label className="flex flex-1 basis-52 flex-col gap-1.5">Username
              <input className="inp" readOnly value={profile.username} />
            </label>
            <label className="flex flex-1 basis-52 flex-col gap-1.5">Email
              <input className="inp" readOnly value={profile.email} />
            </label>
            <label className="flex flex-1 basis-52 flex-col gap-1.5">Role
              <input className="inp" readOnly value={profile.role} />
            </label>
          </div>
        </Section>
      )}
      {profile && <AccountSections profile={{ email: profile.email, verified }} />}
      {sshOffered && (
        <Section title="SSH keys">
          <p className="text-text-secondary">Keys that open an SSH tunnel to your databases.</p>
          <Link to="/account/ssh-keys" className="inline-flex items-center gap-2 text-purple-400 hover:text-purple-300">
            <Terminal className="h-4 w-4" aria-hidden="true" /> Manage SSH keys
          </Link>
        </Section>
      )}
      <Section title="Access keys">
        <p className="text-text-secondary">Keys for the CLI, CI and coding tools. Each acts with your own role.</p>
        <Link to="/account/tokens" className="inline-flex items-center gap-2 text-purple-400 hover:text-purple-300">
          <KeyRound className="h-4 w-4" aria-hidden="true" /> Manage access keys
        </Link>
      </Section>
    </div>
  );
}
