import type { App } from '../../api/apps';
import { useSupportEmail } from '../../hooks/useDeploymentMode';

// Shown while the platform keeps an app stopped because its settings load code
// from outside its image (EXC-844). It has no Start button: starting is refused
// until the cause is removed, so the notice says what to change and where to write.
export function EnvCodeNotice({ app }: { readonly app: App }) {
  const supportEmail = useSupportEmail();
  const suspension = app.suspension;
  if (suspension?.kind !== 'env-code' || app.status !== 'PAUSED') return null;
  return (
    <div
      role="alert"
      className="mb-4 rounded-lg border border-red-500/30 bg-red-500/10 px-4 py-3 text-sm text-red-400"
      data-testid="env-code-notice"
    >
      <p data-testid="env-code-text">Stopped: {suspension.reason}</p>
      <p className="mt-1" data-testid="env-code-help">
        Remove those settings and deploy again. If you need them, send a support ticket that explains what your apps do
        {supportEmail ? (
          <>
            {' '}to <a className="underline" href={`mailto:${supportEmail}`}>{supportEmail}</a>
          </>
        ) : null}
        .
      </p>
    </div>
  );
}
