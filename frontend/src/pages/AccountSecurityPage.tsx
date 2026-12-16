import { Link } from 'react-router-dom';
import { V1Marker } from '../components/layout/V1Marker';
import { ChevronLeft, ShieldCheck } from 'lucide-react';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { useStudioV2 } from '../hooks/useDeploymentMode';
import { AccountPage } from './AccountPage';
import { AccountSections } from './account/AccountSections';

// The person's own sign-in security: two-step sign-in (off by default for customers; platform staff
// are held at its set-up), recovery codes and the browser sessions signed in to the account.
// With studio_v2 these sections are part of the Account page, so the old address shows that page.
export function AccountSecurityPage() {
  useDocumentTitle('Account security');
  const { enabled } = useStudioV2();
  if (enabled) return <AccountPage />;
  return (
    <V1Marker name="AccountSecurityPage">
    <div className="mx-auto max-w-3xl space-y-4" data-testid="account-security-page">
      <Link to="/" className="inline-flex items-center gap-1 text-sm text-text-secondary hover:text-text-primary">
        <ChevronLeft className="h-4 w-4" aria-hidden="true" />Back
      </Link>
      <h1 className="flex items-center gap-2 text-xl font-semibold text-text-primary"><ShieldCheck className="w-5 h-5" aria-hidden="true" /> Account security</h1>
      <AccountSections />
    </div>
    </V1Marker>
  );
}
