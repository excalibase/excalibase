import { useEffect, useRef, useState } from 'react';
import { Check, Copy } from 'lucide-react';
import { Button } from '../Button';
import type { CreatedServiceAccountKey } from '../../api/iam';

// The only place a service account key's secret is ever on screen. It lives in this component's props and nowhere
// else: not in the query cache, not in storage.
export function NewServiceKeyNotice({ created, onDone }: Readonly<{ created: CreatedServiceAccountKey; onDone: () => void }>) {
  const [copy, setCopy] = useState<'idle' | 'copied' | 'failed'>('idle');
  const region = useRef<HTMLElement>(null);
  useEffect(() => region.current?.focus(), []);

  const copySecret = async () => {
    try {
      await navigator.clipboard.writeText(created.secret);
      setCopy('copied');
    } catch {
      setCopy('failed');
    }
  };

  return (
    <section ref={region} tabIndex={-1} aria-label="New service account key" data-testid="new-service-key"
      className="space-y-3 p-4 rounded-lg border border-yellow-500/40 bg-yellow-500/10 focus:outline-none">
      <p role="alert" className="text-sm text-text-primary">
        Copy the secret for key <strong>{created.keyId}</strong> now. It will not be shown again, and it cannot be looked up later. If it is lost, revoke the key and make a new one.
      </p>
      <div className="flex items-center gap-2">
        <code className="flex-1 min-w-0 px-3 py-2 rounded bg-bg-secondary text-text-primary text-xs break-all">{created.secret}</code>
        <button type="button" onClick={() => { void copySecret(); }} aria-label="Copy secret" className="p-2 text-text-secondary hover:text-text-primary rounded">
          {copy === 'copied' ? <Check className="w-4 h-4" /> : <Copy className="w-4 h-4" />}
        </button>
      </div>
      <output className="block text-xs text-text-secondary empty:hidden">
        {copy === 'copied' && 'Secret copied to the clipboard.'}
        {copy === 'failed' && <span className="text-red-400">The browser refused the clipboard; select the text and copy it by hand.</span>}
      </output>
      <Button type="button" onClick={onDone}>I have saved it</Button>
    </section>
  );
}
