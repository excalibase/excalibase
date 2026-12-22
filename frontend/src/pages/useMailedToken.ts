import { useEffect, useState } from 'react';
import { useLocation, useNavigate } from 'react-router-dom';
import { tokenFromFragment } from '../api/accountDelete';

export const INCOMPLETE_LINK = 'This link is incomplete. Open it again from the email.';

// The token is read once and the fragment dropped, so it does not stay in the address bar or the history.
export function useMailedToken(): string {
  const location = useLocation();
  const navigate = useNavigate();
  const [token] = useState(() => tokenFromFragment(location.hash));
  const hasFragment = location.hash !== '';
  useEffect(() => {
    if (hasFragment) navigate({ pathname: location.pathname }, { replace: true, state: location.state });
  }, [hasFragment, navigate, location.pathname, location.state]);
  return token;
}
