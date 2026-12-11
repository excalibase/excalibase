import { useEffect, useState } from 'react';
import { Link, useLocation } from 'react-router-dom';
import { useQueryClient } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { confirmEmailChange, tokenFromFragment } from '../api/account';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { serverErrorMessage } from '../utils/serverError';

type ConfirmState = { kind: 'checking' } | { kind: 'done'; email: string } | { kind: 'failed'; message: string };

// Opened from the link mailed to the new address. It works only signed in as the account that asked.
export function EmailChangeConfirmPage() {
  useDocumentTitle('Confirm your new address');
  const { hash } = useLocation();
  const queryClient = useQueryClient();
  const token = tokenFromFragment(hash);
  const [state, setState] = useState<ConfirmState>(token ? { kind: 'checking' } : { kind: 'failed', message: 'This link is incomplete.' });

  useEffect(() => {
    if (!token) return;
    let cancelled = false;
    confirmEmailChange(token)
      .then(({ email }) => {
        if (cancelled) return;
        setState({ kind: 'done', email });
        void queryClient.invalidateQueries({ queryKey: ['me'] });
      })
      .catch((err: unknown) => { if (!cancelled) setState({ kind: 'failed', message: serverErrorMessage(err, 'Could not confirm the new address') }); });
    return () => { cancelled = true; };
  }, [token, queryClient]);

  return (
    <div className="mx-auto max-w-xl space-y-4" data-testid="email-change-confirm">
      <h1 className="text-xl font-semibold text-text-primary">Confirm your new address</h1>
      {state.kind === 'checking' && <p className="flex items-center gap-2 text-text-secondary"><Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" /> Confirming…</p>}
      {state.kind === 'done' && <output className="block text-text-secondary">Your account now uses {state.email}. Every other session was signed out.</output>}
      {state.kind === 'failed' && (
        <p role="alert" className="text-red-400">{state.message}. The link works once, for an hour, and only while you are signed in as the account that asked.</p>
      )}
      <Link to="/account" className="text-purple-400 hover:underline">Back to your account</Link>
    </div>
  );
}
