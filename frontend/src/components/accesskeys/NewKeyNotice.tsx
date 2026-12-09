import { useEffect, useRef, useState } from 'react';
import { Check, Copy, Download } from 'lucide-react';
import { Button } from '../Button';
import { downloadCsv, newKeyCsv } from '../../api/accessKeysCsv';
import type { IssuedKey } from '../../api/accessKeys';

type CopyState = 'idle' | 'key' | 'secret' | 'failed';

const COPY_BUTTON = 'p-2 text-text-secondary hover:text-text-primary rounded focus:outline-none focus:ring-2 focus:ring-accent-primary';

function ValueRow({ label, value, copyLabel, copied, onCopy }: {
  readonly label: string;
  readonly value: string;
  readonly copyLabel: string;
  readonly copied: boolean;
  readonly onCopy: () => void;
}) {
  return (
    <div>
      <p className="text-xs text-text-secondary mb-1">{label}</p>
      <div className="flex items-center gap-2">
        <code className="flex-1 min-w-0 px-3 py-2 rounded bg-bg-secondary text-text-primary text-xs break-all">{value}</code>
        <button type="button" onClick={onCopy} aria-label={copyLabel} className={COPY_BUTTON}>
          {copied ? <Check className="w-4 h-4" /> : <Copy className="w-4 h-4" />}
        </button>
      </div>
    </div>
  );
}

export function NewKeyNotice({ issued, onDone }: { readonly issued: IssuedKey; readonly onDone: () => void }) {
  const [copy, setCopy] = useState<CopyState>('idle');
  const region = useRef<HTMLDivElement>(null);
  useEffect(() => region.current?.focus(), []);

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
    <div ref={region} tabIndex={-1} role="region" aria-label="New access key" data-testid="new-access-key"
      className="space-y-3 p-4 rounded-lg border border-purple-500/30 bg-purple-500/10 focus:outline-none focus:ring-2 focus:ring-accent-primary">
      <p className="text-sm text-text-primary">
        Copy the secret for <strong>{issued.name}</strong> now. It will not be shown again.
      </p>
      <ValueRow label="Access key ID" value={issued.keyId} copyLabel="Copy key ID" copied={copy === 'key'}
        onCopy={() => { void copyValue(issued.keyId, 'key'); }} />
      <ValueRow label="Secret access key" value={issued.secret} copyLabel="Copy secret" copied={copy === 'secret'}
        onCopy={() => { void copyValue(issued.secret, 'secret'); }} />
      <p className="text-xs text-text-secondary">
        Call the API with the header <code>Authorization: Bearer {issued.isLegacy ? '' : `${issued.keyId}.`}&lt;secret&gt;</code>.
      </p>
      <p role="status" className="text-xs text-text-secondary empty:hidden">
        {copy === 'key' && 'Key ID copied to the clipboard.'}
        {copy === 'secret' && 'Secret copied to the clipboard.'}
        {copy === 'failed' && <span className="text-red-400">The browser refused the clipboard; select the text and copy it by hand.</span>}
      </p>
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="secondary" onClick={saveCsv} className="flex items-center gap-2">
          <Download className="w-4 h-4" /> Download CSV
        </Button>
        <Button type="button" onClick={onDone}>I have saved it</Button>
      </div>
    </div>
  );
}
