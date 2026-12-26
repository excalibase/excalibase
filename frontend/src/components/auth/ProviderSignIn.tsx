import { useEffect, useState, type ReactNode } from 'react';
import { api } from '../../api/client';
import { API_BASE } from '../../api/base';
import { AuthAlert, AuthDivider } from './v2/AuthParts';

const labels: Record<string, string> = { google: 'Google', github: 'GitHub' };

const refusals: Record<string, string> = {
  cancelled: 'Sign-in was cancelled at the provider.',
  state: 'That sign-in link expired or came from another browser. Please try again.',
  email_not_verified: 'The provider has not verified that email address, so it cannot sign you in.',
  deletion_running: 'This account is being deleted.',
  account_conflict: 'That email address belongs to an account that cannot sign in this way.',
  deletion_pending: 'This account is waiting to be deleted. To keep it, use the cancel link in the email we sent you.',
  setup_required: 'This platform has no administrator yet. Finish setup first.',
  invite_only: 'Sign-up here needs an invite. Use the link from your invite.',
  invite_invalid: 'That invite is invalid, expired, or was issued to a different email address.',
  invite_paused: 'This organization is not taking new people at the moment. Ask the person who invited you.',
  unavailable: 'That sign-in provider is not available.',
  admin_github_not_configured: 'GitHub sign-in is not set up for this admin host. Use Google or your password.',
  email_not_allowed: 'Temporary or disposable email addresses are not accepted. Use a permanent address.',
  email_try_again: 'We could not check that email domain right now. Please try again in a minute.',
  signup_rate_limited: 'Too many sign-ups from your network. Please try again later.',
  busy: 'Sign-in is busy right now. Please try again in a few seconds.',
  failed: 'Sign-in failed. Please try again.',
};

// ProviderRefusal explains why a Google or GitHub sign-in came back refused.
export function ProviderRefusal({ reason }: { readonly reason: string | null }) {
  if (!reason) return null;
  return <AuthAlert>{refusals[reason] ?? refusals.failed}</AuthAlert>;
}

// ProviderButtons shows one link per provider the platform has configured.
// The whole exchange happens on the server; the browser only follows links.
export function ProviderButtons({ invite, creditTerms, note, onShown }: {
  readonly invite?: string; readonly creditTerms?: string; readonly note?: ReactNode;
  // Told whether there are provider buttons, and so whether the note is on the page.
  readonly onShown?: (shown: boolean) => void;
}) {
  const [providers, setProviders] = useState<string[]>([]);

  useEffect(() => {
    let cancelled = false;
    api.get<{ providers: string[] }>('/auth/oauth/providers')
      .then((res) => { if (!cancelled) setProviders(res.data.providers ?? []); })
      .catch(() => { if (!cancelled) setProviders([]); });
    return () => { cancelled = true; };
  }, []);

  const shown = providers.length > 0;
  useEffect(() => { onShown?.(shown); }, [shown, onShown]);

  if (!shown) return null;
  const params = new URLSearchParams();
  if (invite) params.set('invite', invite);
  if (creditTerms) params.set('creditTerms', creditTerms);
  const query = params.size > 0 ? `?${params.toString()}` : '';
  // The canvas puts the providers above the form, with the line "or use your email" between.
  const link = 'flex min-h-[42px] w-full items-center justify-center gap-2 rounded-lg border border-border-secondary bg-bg-tertiary px-3.5 py-2.5 text-sm text-text-primary hover:text-text-primary';
  return (
    <>
      <div className="flex flex-col gap-2">
        {providers.map((provider) => (
          <a key={provider} href={`${API_BASE}/auth/oauth/${provider}/start${query}`} className={link}>
            Continue with {labels[provider] ?? provider}
          </a>
        ))}
        {note}
      </div>
      <AuthDivider>or use your email</AuthDivider>
    </>
  );
}
