import { useState } from 'react';
import type { CreatedSdkKey } from '../../../api/sdkKeys';

// The key, shown once. It is not a dialog and nothing closes it but "I have saved it".
export function SdkKeySecret({ created, onDone }: { readonly created: CreatedSdkKey; readonly onDone: () => void }) {
  const [copy, setCopy] = useState<'idle' | 'done' | 'failed'>('idle');
  const copyKey = async () => {
    try {
      await navigator.clipboard.writeText(created.plaintext);
      setCopy('done');
    } catch {
      setCopy('failed');
    }
  };
  return (
    <section aria-label="Just created" data-testid="new-sdk-key" className="flex flex-col gap-3 rounded-lg border border-ok-border bg-ok-surface p-4 text-[13px]">
      <p className="font-semibold text-ok-text">Copy this key now. It will not be shown again.</p>
      {created.keyType === 'secret' && (
        <p className="rounded-lg border border-warn-border bg-warn-surface px-3 py-2 text-warn-text">
          Server only: keep this key on your own server. Never ship it in browser or mobile code.
        </p>
      )}
      <div className="flex gap-2">
        <input readOnly aria-label="New key" className="inp min-w-0 flex-1 font-mono" value={created.plaintext} autoComplete="off" />
        <button type="button" className="btn" aria-label="Copy key" onClick={() => { void copyKey(); }}>Copy</button>
      </div>
      <output className="block text-xs text-text-secondary empty:hidden">
        {copy === 'done' && 'Key copied to the clipboard.'}
        {copy === 'failed' && <span className="text-bad-text">The browser refused the clipboard; select the text and copy it by hand.</span>}
      </output>
      <button type="button" className="pri self-start" onClick={onDone}>I have saved it</button>
    </section>
  );
}
