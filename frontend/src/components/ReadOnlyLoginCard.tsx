import { useClusterSettings } from '../api/clusterSettings';
import { useCreateReadLogin } from '../api/readLogin';
import { serverErrorMessage } from '../utils/serverError';

interface ReadOnlyLoginCardProps {
  readonly projectId: string;
  readonly readerUsername?: string;
  // MySQL has no cluster settings call to tell whether adding the login is on; its login is added through the API.
  readonly engine?: string;
}

function LoginName({ username }: { readonly username: string }) {
  return (
    <div>
      <div className="text-xs text-text-tertiary mb-1">Read-only username</div>
      <code
        data-testid="conn-reader-username"
        className="block bg-bg-tertiary border border-border-primary rounded px-3 py-2 text-xs font-mono text-text-primary break-all"
      >
        {username}
      </code>
    </div>
  );
}

// A project made before the read-only login existed has none; an Admin may add it
// while choosing copies is on. Its password is shown once, here, and not stored.
function CreateLogin({ projectId }: { readonly projectId: string }) {
  const { data: settings } = useClusterSettings(projectId, true);
  const create = useCreateReadLogin(projectId);
  if (create.data) {
    return (
      <div className="space-y-2">
        <p className="text-xs text-text-tertiary">
          The password is shown once. Copy it now; it is not stored and cannot be shown again.
        </p>
        <LoginName username={create.data.username} />
        <code
          data-testid="read-login-password"
          className="block bg-bg-tertiary border border-border-primary rounded px-3 py-2 text-xs font-mono text-text-primary break-all"
        >
          {create.data.password}
        </code>
      </div>
    );
  }
  if (!settings || !settings.canChange || settings.maxCopies < 1) return null;
  return (
    <div className="space-y-2">
      <p className="text-xs text-text-tertiary">
        This database has no read-only login. Add one that can read every table and change nothing.
      </p>
      <button
        type="button"
        data-testid="read-login-create-btn"
        className="btn-secondary text-xs"
        disabled={create.isPending}
        onClick={() => create.mutate()}
      >
        {create.isPending ? 'Creating...' : 'Create read-only login'}
      </button>
      {create.isError && (
        <p className="text-xs text-color-error" role="alert">
          {serverErrorMessage(create.error, 'The read-only login was not created')}
        </p>
      )}
    </div>
  );
}

// ReadOnlyLoginCard shows the login that can read and never write. It works on
// one copy too: there it signs in at the database address; with more copies, at
// the read address (EXC-955).
export function ReadOnlyLoginCard({ projectId, readerUsername, engine }: ReadOnlyLoginCardProps) {
  if (!readerUsername) return engine === 'mysql' ? null : <CreateLogin projectId={projectId} />;
  return (
    <div data-testid="read-login-card">
      <p className="text-xs text-text-tertiary mb-2">
        Read-only login: it can read every table and change nothing. It signs in at the database address on one copy,
        and at the read address when the database runs more copies.
      </p>
      <LoginName username={readerUsername} />
    </div>
  );
}
