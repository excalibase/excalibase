import { useEffect, useRef, useState } from 'react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { useQueryClient } from '@tanstack/react-query';
import { Loader2 } from 'lucide-react';
import { confirmEmailChange, forgetHeldConfirmToken, heldConfirmToken, holdConfirmToken, tokenFromFragment } from '../api/account';
import { useAuthStore } from '../stores/auth-store';
import { useDocumentTitle } from '../hooks/useDocumentTitle';
import { serverErrorMessage } from '../utils/serverError';

const signedOut = (err: unknown): boolean => (err as { response?: { status?: number } }).response?.status === 401;

type ConfirmState = { kind: 'checking' } | { kind: 'done'; email: string } | { kind: 'failed'; message: string };

// Opened from the link mailed to the new address. It works only signed in as the account that asked;
// signed out, the token waits in this tab for one sign-in, which comes back here.
export function EmailChangeConfirmPage() {
  useDocumentTitle('Confirm your new address');
  const { hash, pathname } = useLocation();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const isAuthenticated = useAuthStore((s) => s.isAuthenticated);
  // Read once: the address loses the token right after the first render.
  const [token] = useState(() => tokenFromFragment(hash) || (isAuthenticated ? heldConfirmToken() : ''));
  // StrictMode runs effects twice; the link is spent by the first post.
  const sent = useRef(false);
  const [state, setState] = useState<ConfirmState>(token ? { kind: 'checking' } : { kind: 'failed', message: 'This link is incomplete.' });

  useEffect(() => {
    if (hash) navigate(pathname, { replace: true });
  }, [hash, pathname, navigate]);

  useEffect(() => {
    if (!token || sent.current) return;
    sent.current = true;
    if (!isAuthenticated) {
      holdConfirmToken(token);
      navigate('/login', { replace: true });
      return;
    }
    // Kept until the server answers: a session that expired is a 401, which sends the person to sign in.
    holdConfirmToken(token);
    confirmEmailChange(token)
      .then(({ email }) => {
        forgetHeldConfirmToken();
        setState({ kind: 'done', email });
        void queryClient.invalidateQueries({ queryKey: ['me'] });
      })
      .catch((err: unknown) => {
        if (!signedOut(err)) forgetHeldConfirmToken();
        setState({ kind: 'failed', message: serverErrorMessage(err, 'Could not confirm the new address') });
      });
  }, [token, isAuthenticated, navigate, queryClient]);

  return (
    <div className="mx-auto max-w-xl space-y-4" data-testid="email-change-confirm">
      <h1 className="text-xl font-semibold text-text-primary">Confirm your new address</h1>
      {state.kind === 'checking' && <p className="flex items-center gap-2 text-text-secondary"><Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" /> Confirming…</p>}
      {state.kind === 'done' && <output className="block text-text-secondary">Your account now uses {state.email}. Every other session was signed out.</output>}
      {state.kind === 'failed' && (
        <p role="alert" className="text-red-400">{state.message}. The link works once, for an hour, and only while you are signed in as the account that asked.</p>
      )}
      <Link to="/account/security" className="text-purple-400 hover:underline">Back to your account</Link>
    </div>
  );
}
