import { useEffect, useState } from 'react';
import { Link, useLocation, useNavigate } from 'react-router-dom';
import { Loader2 } from 'lucide-react';
import { revertEmailChange, tokenFromFragment } from '../api/account';
import { Button } from '../components/Button';
import { serverErrorMessage } from '../utils/serverError';

// Opened from the notice mailed to the old address. Undoing is a click, not a page load, so a mail
// scanner that opens links cannot undo a change by itself.
export function EmailChangeRevertPage() {
  const { hash, pathname } = useLocation();
  const navigate = useNavigate();
  // Read once, then taken out of the address so history and the address bar never keep it.
  const [token] = useState(() => tokenFromFragment(hash));
  useEffect(() => {
    if (hash) navigate(pathname, { replace: true });
  }, [hash, pathname, navigate]);
  const [busy, setBusy] = useState(false);
  const [done, setDone] = useState(false);
  const [error, setError] = useState<string | null>(token ? null : 'This link is incomplete.');

  const undo = async () => {
    setBusy(true);
    setError(null);
    try {
      await revertEmailChange(token);
      setDone(true);
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not undo the change'));
    } finally {
      setBusy(false);
    }
  };

  if (done) {
    return (
      <div className="space-y-4" data-testid="email-change-reverted">
        <h2 className="text-lg font-semibold text-text-primary">The change was undone</h2>
        <p className="text-sm text-text-secondary">Your account is back on this address. Every session and access key was signed out. Choose a new password before you sign in.</p>
        <Link to="/forgot-password" className="text-purple-400 hover:text-purple-300 text-sm">Choose a new password</Link>
      </div>
    );
  }
  return (
    <div className="space-y-4">
      <h2 className="text-lg font-semibold text-text-primary">Undo the change of address</h2>
      <p className="text-sm text-text-secondary">This moves your account back to this address, signs out every session and access key, and asks you for a new password.</p>
      <Button type="button" onClick={undo} disabled={busy || !token}>
        {busy && <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" />} Undo the change
      </Button>
      {error && <p role="alert" className="text-sm text-bad-text">{error}</p>}
    </div>
  );
}
