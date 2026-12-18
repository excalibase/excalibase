import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { AccountPage } from './AccountPage';

// The person's own sign-in security (two-step sign-in, recovery codes, browser sessions) is part of the Account page,
// so the old address shows that page.
export function AccountSecurityPage() {
  useDocumentTitle('Account security');
  return <AccountPage />;
}
