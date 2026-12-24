import { useHoldSecret } from '../hooks/useHoldSecret';
import { useClusterSettings } from '../api/clusterSettings';
import { useCreateReadLogin, type ReadLogin } from '../api/readLogin';
import { serverErrorMessage } from '../utils/serverError';

type CreateReadLogin = ReturnType<typeof useCreateReadLogin>;

interface ReadOnlyLoginCardProps {
  readonly projectId: string;
  readonly readerUsername?: string;
  // MySQL has no cluster settings call to tell whether adding the login is on; Studio adds none for it.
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

function Password({ login }: { readonly login: ReadLogin }) {
  useHoldSecret('read-login-password', true);
  return (
    <div className="space-y-2" data-testid="read-login-card">
      <p className="text-xs text-text-tertiary">
        The password is shown once. Copy it now; it cannot be shown again.
      </p>
      <LoginName username={login.username} />
      <code
        data-testid="read-login-password"
        className="block bg-bg-tertiary border border-border-primary rounded px-3 py-2 text-xs font-mono text-text-primary break-all"
      >
        {login.password}
      </code>
    </div>
  );
}

// A project made before the read-only login existed has none; an Admin may add it
// when the server offers it.
function CreateButton({ projectId, create }: { readonly projectId: string; readonly create: CreateReadLogin }) {
  const { data: settings } = useClusterSettings(projectId, true);
  if (!settings?.canChange || !settings.readLoginOffered) return null;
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
        {create.isPending ? 'Creating…' : 'Create read-only login'}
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
// the read address (EXC-955). The mutation lives here, so the one-time password
// stays on screen after the credentials refresh that follows creating the login.
// Studio adds the login for Postgres only; a MySQL project's is added through the API.
export function ReadOnlyLoginCard({ projectId, readerUsername, engine }: ReadOnlyLoginCardProps) {
  const create = useCreateReadLogin(projectId);
  if (create.data) return <Password login={create.data} />;
  if (readerUsername) {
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
  return engine === 'mysql' ? null : <CreateButton projectId={projectId} create={create} />;
}
