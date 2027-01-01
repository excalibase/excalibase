import { useParams } from 'react-router-dom';
import { AuthSettingsSections } from '../../../pages/AuthSettingsPage';
import { useAuthSettings } from '../../../api/authSettings';
import { useProjectRead } from '../../../hooks/useProjectGate';
import { RoleHidden } from '../../shared/RoleHidden';
import { HeadingShiftProvider } from '../../ui/Heading';
import { ErrorState } from '../../ui/v2/ErrorState';
import { PageHeader } from '../../ui/v2/PageParts';
import { serverErrorMessage, serverErrorStatus } from '../../../utils/serverError';
import { LoadingRows } from '../../project/v2/ProjectPage';

// How the project's end users sign up and sign in: the site URL, sign-in methods, hooks and MFA.
// The cards and the routes they call are the v1 page's own; loading and failure use the States board.
export function AuthSettingsV2() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const read = useProjectRead(projectId, 'developer');
  // The server decides: access given for this one project is not in the role Studio knows. The role only words a refusal.
  const settings = useAuthSettings(projectId);
  const refused = serverErrorStatus(settings.error) === 403;
  const refusedByRole = refused && read.blocked;
  const roleLoading = !read.ask && !read.blocked;
  const waiting = settings.isPending || (refused && roleLoading);
  return (
    <div className="mx-auto w-full max-w-2xl space-y-6" data-testid="auth-settings-page">
      <PageHeader title="Auth settings" description="How people sign up and sign in to this project's apps." />
      {refusedByRole && <RoleHidden projectId={projectId} developer="The auth settings" />}
      {waiting && <LoadingRows label="Loading the auth settings" />}
      {settings.isError && !refusedByRole && !waiting && (
        <ErrorState title="Could not load the auth settings." onRetry={() => { void settings.refetch(); }}>
          {serverErrorMessage(settings.error, 'Nothing was changed; try again in a moment.')}
        </ErrorState>
      )}
      {settings.isSuccess && <HeadingShiftProvider by={2}><AuthSettingsSections /></HeadingShiftProvider>}
    </div>
  );
}
