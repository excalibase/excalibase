import { useEffect, useState } from 'react';
import { api } from '../../api/client';
import { API_BASE } from '../../api/base';
import { AuthAlert, AuthDivider } from './v2/AuthParts';
import { useAuthV2 } from './v2/AuthLook';

const labels: Record<string, string> = { google: 'Google', github: 'GitHub' };

const refusals: Record<string, string> = {
  cancelled: 'Sign-in was cancelled at the provider.',
  state: 'That sign-in link expired or came from another browser. Please try again.',
  email_not_verified: 'The provider has not verified that email address, so it cannot sign you in.',
  account_conflict: 'That email address belongs to an account that cannot sign in this way.',
  setup_required: 'This platform has no administrator yet. Finish setup first.',
  invite_only: 'Sign-up here needs an invite. Use the link from your invite.',
  invite_invalid: 'That invite is invalid, expired, or was issued to a different email address.',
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
export function ProviderButtons({ invite, creditTerms }: { readonly invite?: string; readonly creditTerms?: string }) {
  const [providers, setProviders] = useState<string[]>([]);

  useEffect(() => {
    let cancelled = false;
    api.get<{ providers: string[] }>('/auth/oauth/providers')
      .then((res) => { if (!cancelled) setProviders(res.data.providers ?? []); })
      .catch(() => { if (!cancelled) setProviders([]); });
    return () => { cancelled = true; };
  }, []);

  const v2 = useAuthV2();
  if (providers.length === 0) return null;
  const params = new URLSearchParams();
  if (invite) params.set('invite', invite);
  if (creditTerms) params.set('creditTerms', creditTerms);
  const query = params.size > 0 ? `?${params.toString()}` : '';
  // The canvas puts the providers above the form, with the line "or use your email" between.
  const link = v2
    ? 'flex min-h-[42px] w-full items-center justify-center gap-2 rounded-lg border border-border-secondary bg-bg-tertiary px-3.5 py-2.5 text-sm text-text-primary hover:text-text-primary'
    : 'block w-full text-center px-3 py-2.5 rounded-lg border border-border-primary text-text-primary hover:bg-bg-secondary transition-colors text-sm';
  return (
    <>
      <div className={v2 ? 'flex flex-col gap-2' : 'space-y-2'}>
        {providers.map((provider) => (
          <a key={provider} href={`${API_BASE}/auth/oauth/${provider}/start${query}`} className={link}>
            Continue with {labels[provider] ?? provider}
          </a>
        ))}
      </div>
      {v2 && <AuthDivider>or use your email</AuthDivider>}
    </>
  );
}
