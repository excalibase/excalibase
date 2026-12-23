import { useState } from 'react';
import { downloadCsv, newKeyCsv } from '../../../api/accessKeysCsv';
import type { IssuedKey } from '../../../api/accessKeys';
import { useHoldSecret } from '../../../hooks/useHoldSecret';
import { formatInstant } from '../../../utils/instant';

type CopyState = 'idle' | 'key' | 'secret' | 'token' | 'failed';

const MONO = 'inp flex-1 min-w-0 font-mono';

interface Props {
  readonly issued: IssuedKey;
  // The name of the policy that narrows the key, when it has one.
  readonly policy?: string;
  readonly onDone: () => void;
}

// The key id and the secret as the one value a tool asks for, so nobody has to join them by hand.
function ReadyToken({ value, onCopy }: { readonly value: string; readonly onCopy: () => void }) {
  const [shown, setShown] = useState(false);
  return (
    <div className="flex flex-col gap-1.5">
      <label htmlFor="issued-token">Access token</label>
      <div className="flex gap-2">
        <input id="issued-token" readOnly type={shown ? 'text' : 'password'} value={value} className={MONO} autoComplete="off" aria-describedby="issued-token-hint" />
        <button type="button" className="btn" aria-label={shown ? 'Hide access token' : 'Show access token'} onClick={() => setShown(!shown)}>{shown ? 'Hide' : 'Show'}</button>
        <button type="button" className="btn" aria-label="Copy access token" onClick={onCopy}>Copy</button>
      </div>
      <p id="issued-token-hint" className="text-xs text-text-secondary">Key id and secret in one value. Paste this where a tool asks for a token.</p>
    </div>
  );
}

// KeyCreated board: the secret, shown once. It holds the shell while it is on screen; only "I have saved it" ends it.
export function KeySecretPanel({ issued, policy, onDone }: Props) {
  useHoldSecret('access-key-secret', true);
  const [copy, setCopy] = useState<CopyState>('idle');
  const [shown, setShown] = useState(false);

  const copyValue = async (value: string, done: CopyState) => {
    try {
      await navigator.clipboard.writeText(value);
      setCopy(done);
    } catch {
      setCopy('failed');
    }
  };
  const saveCsv = () => downloadCsv(`excalibase-access-key-${issued.keyId}.csv`, newKeyCsv(issued));

  return (
    <section aria-label="Just created" data-testid="new-access-key" className="flex flex-col gap-3.5 px-5 py-4 text-[13px]">
      <p className="rounded-[10px] border border-ok-border bg-ok-surface px-3.5 py-3 font-semibold text-ok-text">
        Copy the secret now. We store only a hash and cannot show it again.
      </p>
      <div className="flex flex-col gap-1.5">
        <label htmlFor="issued-key-id">Key id</label>
        <div className="flex gap-2">
          <input id="issued-key-id" readOnly value={issued.keyId} className={MONO} />
          <button type="button" className="btn" aria-label="Copy key id" onClick={() => { void copyValue(issued.keyId, 'key'); }}>Copy</button>
        </div>
      </div>
      <div className="flex flex-col gap-1.5">
        <label htmlFor="issued-secret">Secret</label>
        <div className="flex gap-2">
          <input id="issued-secret" readOnly type={shown ? 'text' : 'password'} value={issued.secret} className={MONO} autoComplete="off" />
          <button type="button" className="btn" aria-label={shown ? 'Hide secret' : 'Show secret'} onClick={() => setShown(!shown)}>{shown ? 'Hide' : 'Show'}</button>
          <button type="button" className="btn" aria-label="Copy secret" onClick={() => { void copyValue(issued.secret, 'secret'); }}>Copy</button>
        </div>
      </div>
      {!issued.isLegacy && <ReadyToken value={issued.bearer} onCopy={() => { void copyValue(issued.bearer, 'token'); }} />}
      <p className="text-xs text-text-secondary">
        Name: <b className="text-text-primary">{issued.name}</b>
        {policy && <> · Policy: <b className="text-text-primary">{policy}</b></>}
        {issued.expiresAt && <> · Expires {formatInstant(issued.expiresAt, 'date')}</>}
      </p>
      <p className="text-xs text-text-secondary">
        Call the API with the header <code>Authorization: Bearer {issued.isLegacy ? '' : `${issued.keyId}.`}&lt;secret&gt;</code>.
      </p>
      <output className="block text-xs text-text-secondary empty:hidden">
        {copy === 'key' && 'Key id copied to the clipboard.'}
        {copy === 'secret' && 'Secret copied to the clipboard.'}
        {copy === 'token' && 'Access token copied to the clipboard.'}
        {copy === 'failed' && <span className="text-bad-text">The browser refused the clipboard; select the text and copy it by hand.</span>}
      </output>
      <div className="-mx-5 -mb-4 flex items-center gap-2 border-t border-border-primary px-5 py-3.5">
        <button type="button" className="btn" onClick={saveCsv}>Download .csv</button>
        <button type="button" className="pri ml-auto" onClick={onDone}>I have saved it</button>
      </div>
    </section>
  );
}
