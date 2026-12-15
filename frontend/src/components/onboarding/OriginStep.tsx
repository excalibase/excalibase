import { useState } from 'react';
import { apiErrorMessage } from '../../api/apps';
import { useAddCorsOrigin } from '../../api/projectCors';

// An origin is a scheme, a host and maybe a port; a path or a bare host would never match a browser's Origin header.
export function isOrigin(text: string): boolean {
  try {
    const url = new URL(text);
    return (url.protocol === 'http:' || url.protocol === 'https:') && url.origin === text && url.host !== '';
  } catch {
    return false;
  }
}

export function OriginStep({ projectId, canWrite }: { readonly projectId: string; readonly canWrite: boolean }) {
  const add = useAddCorsOrigin(projectId);
  const [origin, setOrigin] = useState('');
  const [error, setError] = useState('');
  if (!canWrite) return null;
  const submit = async () => {
    const value = origin.trim();
    if (!isOrigin(value)) {
      setError('Enter the full address of your site, such as http://localhost:5173, with no path.');
      return;
    }
    setError('');
    try {
      await add.mutateAsync(value);
      setOrigin('');
    } catch (err) {
      setError(apiErrorMessage(err, 'The origin could not be added'));
    }
  };
  return (
    <div className="flex flex-col gap-1">
      <div className="flex gap-2">
        <input className="inp min-w-0 flex-1" aria-label="Allowed origin" placeholder="http://localhost:5173" value={origin} onChange={(event) => setOrigin(event.target.value)} onKeyDown={(event) => { if (event.key === 'Enter') { event.preventDefault(); void submit(); } }} />
        <button type="button" className="btn" disabled={add.isPending} onClick={() => void submit()}>Add</button>
      </div>
      {error && <p role="alert" className="text-xs text-bad-text">{error}</p>}
    </div>
  );
}
