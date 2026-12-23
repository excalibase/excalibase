import { useState } from 'react';
import { LoadingRows } from '../components/project/v2/ProjectPage';
import { useNavigate } from 'react-router-dom';
import { useForm } from '@tanstack/react-form';
import { Lock, Loader2, Copy, Check, AlertTriangle, KeyRound, UserPlus } from 'lucide-react';
import { useVaultStatus, useInitVault, useUnsealVault } from '../hooks/useVault';
import { useSetupStatus, useRegisterAdmin } from '../hooks/useSetup';
import { useAuthStore } from '../stores/auth-store';
import { useUnsavedVaultKeys } from '../stores/unsaved-vault-keys';
import { useHoldSecret } from '../hooks/useHoldSecret';
import { SealedVaultSignIn } from '../components/auth/SealedVaultSignIn';
import {
  NewPasswordFields,
  newPasswordReady,
  passwordProblem,
} from '../components/auth/NewPasswordFields';
import { serverErrorMessage } from '../utils/serverError';
import { usernameError } from '../utils/names';
import { countOf } from '../utils/plural';

type Step = 'init' | 'shares' | 'unseal' | 'admin' | 'done';

const CLIPBOARD_CLEAR_MS = 30_000;
const SETUP_INPUT_CLASS =
  'inp w-full pr-10';

export function SetupPage() {
  const navigate = useNavigate();
  const { data: vaultStatus, isLoading: vaultLoading } = useVaultStatus();
  const { data: setupStatus, isLoading: setupLoading } = useSetupStatus();
  const initMutation = useInitVault();
  const unsealMutation = useUnsealVault();
  const registerMutation = useRegisterAdmin();
  const setAuth = useAuthStore((s) => s.setAuth);
  const clearAuth = useAuthStore((s) => s.clearAuth);
  const signedIn = useAuthStore((s) => s.isAuthenticated);

  const issuedKeys = useUnsavedVaultKeys((s) => s.keys);
  const confirmSaved = useUnsavedVaultKeys((s) => s.confirm);
  useHoldSecret('vault-unseal-keys', issuedKeys !== null);
  const [copiedShare, setCopiedShare] = useState<string | null>(null);
  const [confirmedSaved, setConfirmedSaved] = useState(false);
  const [shareInput, setShareInput] = useState('');
  const [unsealError, setUnsealError] = useState<string | null>(null);
  const [passwordConfirm, setPasswordConfirm] = useState('');

  const initForm = useForm({
    defaultValues: { shares: '5', threshold: '3' },
    onSubmit: async ({ value }) => {
      const sharesNum = Number(value.shares);
      const thresholdNum = Number(value.threshold);
      // A refusal is shown from initMutation.error; the catch keeps it from
      // also escaping as an unhandled rejection.
      await initMutation
        .mutateAsync({ shares: sharesNum, threshold: thresholdNum })
        .catch((err: { response?: { status?: number } }) => {
          // The session ended: sign in again, here.
          if (err.response?.status === 401) clearAuth();
        });
    },
  });

  const adminForm = useForm({
    defaultValues: { username: '', email: '', password: '', setupToken: '' },
    onSubmit: async ({ value }) => {
      // A refusal is shown from registerMutation.error.
      const data = await registerMutation
        .mutateAsync({ ...value, setupToken: value.setupToken.trim() })
        .catch(() => null);
      if (!data) return;
      // The server set the httpOnly session cookie on the response.
      setAuth({
        id: data.user.id,
        username: data.user.username,
        email: data.user.email,
        role: data.user.role,
      });
      navigate('/', { replace: true });
    },
  });

  if (!issuedKeys && (vaultLoading || setupLoading || !vaultStatus || !setupStatus)) {
    return (
      <LoadingRows label="Loading" />
    );
  }

  // Order: vault init → shares display → vault unseal → admin user → done.
  // The shares step is sticky once issuedKeys is set so the operator can
  // confirm they saved the shares — even though the backend reports
  // initialized immediately after init returns. Only when the user clicks
  // Continue (which clears issuedKeys) does the wizard advance to unseal.
  function resolveStep(): Step {
    // Register the admin first: vault init/unseal/rekey now require an operator
    // credential (SEC-C1), and registering the first admin (auto-promoted) mints
    // the PAT the api client then sends on those calls. In auto-unseal
    // deployments the vault is already initialized, so we go straight to done.
    if (issuedKeys) return 'shares';
    if (!setupStatus?.hasAdmin) return 'admin';
    if (!vaultStatus?.initialized) return 'init';
    if (vaultStatus.sealed) return 'unseal';
    return 'done';
  }
  const step: Step = resolveStep();

  if (step === 'init') {
    return (
      <div data-testid="vault-setup-init">
        <Header
          icon={<KeyRound className="w-5 h-5 text-purple-400" />}
          title="Initialize Vault"
          subtitle="First-run secret store setup"
        />
        <p className="text-sm text-text-secondary mb-6">
          The vault stores all platform secrets (database credentials, signing keys). It is
          encrypted with a master key split via Shamir&apos;s Secret Sharing.
        </p>

        {!signedIn ? (
          <SealedVaultSignIn purpose="initialize" />
        ) : (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              e.stopPropagation();
              void initForm.handleSubmit();
            }}
          >
            <div className="grid grid-cols-2 gap-3 mb-4">
              <initForm.Field
                name="shares"
                validators={{
                  onChange: ({ value }) => validateInteger(value, 1, 10, 'Total shares'),
                }}
              >
                {(field) => (
                  <NumericField
                    label="Total shares (1–10)"
                    field={field}
                    testId="vault-init-shares"
                  />
                )}
              </initForm.Field>

              <initForm.Field
                name="threshold"
                validators={{
                  onChangeListenTo: ['shares'],
                  onChange: ({ value, fieldApi }) => {
                    const shares = Number(fieldApi.form.getFieldValue('shares'));
                    const max = Number.isFinite(shares) && shares > 0 ? shares : 10;
                    return validateInteger(value, 1, max, 'Threshold');
                  },
                }}
              >
                {(field) => (
                  <NumericField
                    label="Threshold (≤ shares)"
                    field={field}
                    testId="vault-init-threshold"
                  />
                )}
              </initForm.Field>
            </div>

            {initMutation.isError && (
              <ErrorBanner
                message={serverErrorMessage(initMutation.error, 'The vault was not initialized')}
              />
            )}

            <initForm.Subscribe selector={(s) => [s.canSubmit, s.isSubmitting] as const}>
              {([canSubmit, isSubmitting]) => (
                <button
                  type="submit"
                  disabled={!canSubmit || isSubmitting}
                  className="pri w-full justify-center"
                  data-testid="vault-init-submit"
                >
                  {isSubmitting && <Loader2 className="w-4 h-4 animate-spin" />}
                  Initialize Vault
                </button>
              )}
            </initForm.Subscribe>
          </form>
        )}
      </div>
    );
  }

  if (step === 'shares' && issuedKeys) {
    const copy = async (share: string) => {
      try {
        await navigator.clipboard.writeText(share);
        setCopiedShare(share);
        setTimeout(() => setCopiedShare((cur) => (cur === share ? null : cur)), 2_000);
        // Defence-in-depth: clear the clipboard after a window to reduce
        // share exposure if the user forgets to do so.
        setTimeout(() => {
          void navigator.clipboard.writeText('').catch(() => {});
        }, CLIPBOARD_CLEAR_MS);
      } catch {
        // Clipboard API unavailable (Firefox without HTTPS, denied perms);
        // fall back silently — operator can still triple-click and copy manually.
      }
    };

    return (
      <div data-testid="vault-setup-shares">
        <Header
          icon={<AlertTriangle className="w-5 h-5 text-warn-text" />}
          iconBg="amber"
          title="Save these shares"
          subtitle="Shown once — never again"
        />

        <div className="mb-4 px-3 py-2 rounded-lg bg-warn-surface border border-warn-border text-xs text-warn-text">
          Distribute shares across separate trusted people. Losing more than{' '}
          {countOf(issuedKeys.shares.length - issuedKeys.threshold, 'share')} makes the vault unrecoverable.
          Clipboard auto-clears after 30 seconds.
        </div>

        <div className="space-y-2 mb-4">
          {issuedKeys.shares.map((share, idx) => (
            <div
              key={share}
              className="flex items-center gap-2 px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg"
            >
              <span className="text-xs font-medium text-text-secondary w-12">#{idx + 1}</span>
              <code className="flex-1 text-xs font-mono text-text-primary truncate">{share}</code>
              <button
                onClick={() => void copy(share)}
                className="p-1.5 rounded hover:bg-surface-hover text-text-secondary hover:text-text-primary transition-colors"
                data-testid={`vault-share-copy-${idx}`}
              >
                {copiedShare === share ? (
                  <Check className="w-3.5 h-3.5 text-ok-text" />
                ) : (
                  <Copy className="w-3.5 h-3.5" />
                )}
              </button>
            </div>
          ))}
        </div>

        <button
          type="button"
          onClick={() => downloadKeys(issuedKeys.shares)}
          className="w-full mb-3 px-3 py-2 rounded-lg border border-border-primary text-sm text-text-primary hover:bg-surface-hover"
          data-testid="vault-shares-download"
        >
          Download as a text file
        </button>

        <p className="mb-4 text-xs text-text-secondary" data-testid="vault-shares-warning">
          Do not close or reload this page before you have saved them.
          {vaultStatus?.unsealProvider !== 'awskms' && (
            <>
              {' '}If they are lost, an admin can still make new ones while the vault stays open (
              <code>POST /api/vault/rekey</code>, see the self-hosting guide). After the next restart
              there is no way to.
            </>
          )}
        </p>

        <label className="flex items-start gap-2 mb-4 cursor-pointer">
          <input
            type="checkbox"
            checked={confirmedSaved}
            onChange={(e) => setConfirmedSaved(e.target.checked)}
            className="mt-0.5"
            data-testid="vault-shares-confirm"
          />
          <span className="text-xs text-text-secondary">
            I have saved these shares securely. I understand they will not be shown again.
          </span>
        </label>

        <button
          onClick={() => {
            confirmSaved();
            setConfirmedSaved(false);
          }}
          disabled={!confirmedSaved}
          className="pri w-full justify-center"
          data-testid="vault-shares-continue"
        >
          Continue
        </button>
      </div>
    );
  }

  if (step === 'unseal' && vaultStatus) {
    return (
      <div data-testid="vault-setup-unseal">
        <Header
          icon={<Lock className="w-5 h-5 text-purple-400" />}
          title="Unseal Vault"
          subtitle={vaultStatus.threshold ? `${vaultStatus.progress} of ${vaultStatus.threshold} shares submitted` : 'Sign in to submit unseal shares'}
        />

        <div className="mb-4 h-1.5 rounded-full bg-bg-secondary overflow-hidden">
          <div
            className="h-full bg-accent-primary transition-all"
            style={{
              width: `${
                vaultStatus.threshold ? ((vaultStatus.progress ?? 0) / vaultStatus.threshold) * 100 : 0
              }%`,
            }}
          />
        </div>

        {vaultStatus.unsealProvider === 'manual' && (
          <p data-testid="vault-unseal-manual-note" className="mb-4 text-xs text-text-secondary">
            This platform uses manual unseal: the vault is sealed after every restart of
            provisioning, and projects, sign-ins to apps and backups wait until an admin enters the
            unseal key here or with <code>excalibase-provisioning vault unseal</code>. The key is
            never stored on the server.
          </p>
        )}

        {!signedIn ? (
          <SealedVaultSignIn />
        ) : (
          <form
            onSubmit={(e) => {
              e.preventDefault();
              setUnsealError(null);
              unsealMutation.mutate(shareInput.trim(), {
                onSuccess: () => {
                  setShareInput('');
                },
                onError: (err) => {
                  // The session ended: sign in again, here, not on /login.
                  if ((err as { response?: { status?: number } }).response?.status === 401) {
                    clearAuth();
                    return;
                  }
                  setUnsealError(serverErrorMessage(err, 'The share was not accepted'));
                },
              });
            }}
          >
            <label className="block mb-3">
              <span className="text-xs font-medium text-text-secondary">Unseal share</span>
              <input
                type="password"
                autoComplete="off"
                spellCheck={false}
                value={shareInput}
                onChange={(e) => setShareInput(e.target.value)}
                placeholder="Paste a share..."
                className="inp mt-1 w-full font-mono"
                data-testid="vault-unseal-input"
                required
              />
            </label>

            {unsealError && <ErrorBanner message={unsealError} />}

            <button
              type="submit"
              disabled={unsealMutation.isPending || !shareInput.trim()}
              className="pri w-full justify-center"
              data-testid="vault-unseal-submit"
            >
              {unsealMutation.isPending && <Loader2 className="w-4 h-4 animate-spin" />}
              Submit share
            </button>
          </form>
        )}
      </div>
    );
  }

  if (step === 'admin') {
    return (
      <div data-testid="vault-setup-admin">
        <Header
          icon={<UserPlus className="w-5 h-5 text-purple-400" />}
          title="Create platform admin"
          subtitle="First user becomes platform_admin"
        />

        <form
          onSubmit={(e) => {
            e.preventDefault();
            e.stopPropagation();
            if (!newPasswordReady(adminForm.state.values.password, passwordConfirm)) return;
            void adminForm.handleSubmit();
          }}
        >
          <adminForm.Field
            name="username"
            validators={{
              onChange: ({ value }) => usernameError(value.trim()),
            }}
          >
            {(field) => (
              <TextField
                label="Username"
                type="text"
                autoComplete="username"
                field={field}
                testId="admin-username"
                placeholder="admin"
              />
            )}
          </adminForm.Field>

          <adminForm.Field
            name="email"
            validators={{
              onChange: ({ value }) =>
                /^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(value) ? undefined : 'Enter a valid email',
            }}
          >
            {(field) => (
              <TextField
                label="Email"
                type="email"
                autoComplete="email"
                field={field}
                testId="admin-email"
                placeholder="you@company.com"
              />
            )}
          </adminForm.Field>

          <adminForm.Field
            name="password"
            validators={{
              onChange: ({ value }) => passwordProblem(value),
            }}
          >
            {(field) => (
              <div className="mb-3">
                <NewPasswordFields
                  id="admin-password"
                  label="Password"
                  password={field.state.value}
                  confirm={passwordConfirm}
                  onPasswordChange={field.handleChange}
                  onConfirmChange={setPasswordConfirm}
                  testId="admin-password"
                  inputClassName={SETUP_INPUT_CLASS}
                />
              </div>
            )}
          </adminForm.Field>

          <adminForm.Field
            name="setupToken"
            validators={{
              onChange: ({ value }) =>
                value.trim().length === 0 ? 'Setup token is required' : undefined,
            }}
          >
            {(field) => (
              <TextField
                label="Setup token"
                type="password"
                autoComplete="off"
                field={field}
                testId="admin-setup-token"
                hint="printed in the server log on first start"
              />
            )}
          </adminForm.Field>

          {registerMutation.isError && (
            <ErrorBanner
              message={serverErrorMessage(registerMutation.error, 'The admin was not created')}
            />
          )}

          <adminForm.Subscribe
            selector={(s) => [s.canSubmit, s.isSubmitting, s.values.password] as const}
          >
            {([canSubmit, isSubmitting, password]) => (
              <button
                type="submit"
                disabled={
                  !canSubmit || isSubmitting || !newPasswordReady(password, passwordConfirm)
                }
                className="pri w-full justify-center"
                data-testid="admin-submit"
              >
                {isSubmitting && <Loader2 className="w-4 h-4 animate-spin" />}
                Create admin & sign in
              </button>
            )}
          </adminForm.Subscribe>
        </form>
      </div>
    );
  }

  // step === 'done' — vault unsealed AND admin exists; guard redirects away
  return (
    <LoadingRows label="Loading" />
  );
}

// ----------------------------------------------------------------------------
// Helpers — kept inside the file because they are wizard-specific styling.

function downloadKeys(shares: readonly string[]) {
  const url = URL.createObjectURL(new Blob([`${shares.join('\n')}\n`], { type: 'text/plain' }));
  const link = document.createElement('a');
  link.href = url;
  link.download = 'excalibase-unseal-keys.txt';
  link.click();
  URL.revokeObjectURL(url);
}

function validateInteger(raw: string, min: number, max: number, label: string): string | undefined {
  const n = Number(raw);
  if (!Number.isInteger(n) || n < min || n > max) {
    return `${label} must be an integer between ${min} and ${max}`;
  }
  return undefined;
}

interface FieldApiLike<T> {
  state: { value: T; meta: { errors: unknown[]; isTouched: boolean } };
  handleChange: (value: T) => void;
  handleBlur: () => void;
}

interface NumericFieldProps {
  readonly label: string;
  readonly field: FieldApiLike<string>;
  readonly testId: string;
}

function NumericField({ label, field, testId }: NumericFieldProps) {
  const error = field.state.meta.isTouched
    ? (field.state.meta.errors[0] as string | undefined)
    : undefined;
  return (
    <label className="block">
      <span className="text-xs font-medium text-text-secondary">{label}</span>
      <input
        type="text"
        inputMode="numeric"
        pattern="[0-9]*"
        value={field.state.value}
        onChange={(e) => field.handleChange(e.target.value)}
        onBlur={field.handleBlur}
        className="inp mt-1 w-full"
        data-testid={testId}
      />
      {error && (
        <span className="text-[10px] text-bad-text mt-1 block" data-testid={`${testId}-error`}>
          {error}
        </span>
      )}
    </label>
  );
}

interface TextFieldProps {
  readonly label: string;
  readonly type: 'text' | 'email' | 'password';
  readonly autoComplete: string;
  readonly field: FieldApiLike<string>;
  readonly testId: string;
  readonly hint?: string;
  readonly placeholder?: string;
}

function TextField({
  label,
  type,
  autoComplete,
  field,
  testId,
  hint,
  placeholder,
}: TextFieldProps) {
  const error = field.state.meta.isTouched
    ? (field.state.meta.errors[0] as string | undefined)
    : undefined;
  return (
    <label className="block mb-3">
      <span className="text-xs font-medium text-text-secondary">{label}</span>
      <input
        type={type}
        autoComplete={autoComplete}
        value={field.state.value}
        onChange={(e) => field.handleChange(e.target.value)}
        onBlur={field.handleBlur}
        placeholder={placeholder}
        className="inp mt-1 w-full"
        data-testid={testId}
        required
      />
      {hint && !error && <span className="text-[10px] text-text-tertiary mt-1 block">{hint}</span>}
      {error && (
        <span className="text-[10px] text-bad-text mt-1 block" data-testid={`${testId}-error`}>
          {error}
        </span>
      )}
    </label>
  );
}

interface HeaderProps {
  readonly icon: React.ReactNode;
  readonly iconBg?: 'purple' | 'amber';
  readonly title: string;
  readonly subtitle: string;
}

function Header({ icon, iconBg = 'purple', title, subtitle }: HeaderProps) {
  const bg =
    iconBg === 'amber'
      ? 'bg-warn-surface border-warn-border'
      : 'bg-warn-header border-border-secondary';
  return (
    <div className="flex items-center gap-3 mb-4">
      <div className={`w-9 h-9 rounded-lg border flex items-center justify-center ${bg}`}>
        {icon}
      </div>
      <div>
        <h1 className="text-lg font-semibold text-text-primary">{title}</h1>
        <p className="text-xs text-text-secondary">{subtitle}</p>
      </div>
    </div>
  );
}

function ErrorBanner({ message }: { readonly message: string }) {
  return (
    <div className="mb-3 px-3 py-2 rounded-lg bg-bad-surface border border-bad-border text-xs text-bad-text">
      {message}
    </div>
  );
}
