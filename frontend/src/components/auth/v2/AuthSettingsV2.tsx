import { AuthSettingsSections } from '../../../pages/AuthSettingsPage';
import { HeadingShiftProvider } from '../../ui/Heading';
import { PageHeader } from '../../ui/v2/PageParts';

// How the project's end users sign up and sign in: the site URL, sign-in methods, hooks and MFA.
// The cards and the routes they call are the v1 page's own.
export function AuthSettingsV2() {
  return (
    <div className="max-w-2xl space-y-6" data-testid="auth-settings-page">
      <PageHeader title="Auth settings" description="How people sign up and sign in to this project's apps." />
      <HeadingShiftProvider by={2}><AuthSettingsSections /></HeadingShiftProvider>
    </div>
  );
}
