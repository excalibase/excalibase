import { useState } from 'react';
import { Button } from '../../../Button';
import { useCreateBulk, usePreviewBulk, type BulkProgress } from '../../../../api/creditBulk';
import { dollars } from '../../../../pages/usage/creditsFormat';
import { serverErrorMessage } from '../../../../utils/serverError';
import { BulkConfirmDialog } from './BulkConfirmDialog';
import { BulkPreviewTable } from './BulkPreviewTable';
import { BulkProgressView } from './BulkProgressView';
import { centsFromDollars, emptyBulkForm, filterOf, grantProblem, type BulkFormValues } from './bulkForm';

const WHO_KEYS: ReadonlySet<keyof BulkFormValues> = new Set(['createdBefore', 'excludeGranted', 'campaign']);
const FIELD = 'mt-1 w-full rounded-lg bg-bg-secondary border border-border-primary p-2 text-text-primary';

// Credits → Grant to many: pick the accounts, see who they are, then grant one amount to each org once.
export function BulkGrantPanel() {
  const [form, setForm] = useState<BulkFormValues>(emptyBulkForm);
  const [confirming, setConfirming] = useState(false);
  const [result, setResult] = useState<BulkProgress | null>(null);
  const preview = usePreviewBulk();
  const create = useCreateBulk();
  const filter = filterOf(form);
  const cents = centsFromDollars(form.amount);
  const problem = grantProblem(form);
  const count = preview.data?.count ?? 0;
  // Changing who is reached throws the preview away; the amount and the reason do not change who is reached.
  const set = <K extends keyof BulkFormValues>(key: K, value: BulkFormValues[K]) => {
    setForm((current) => ({ ...current, [key]: value }));
    if (WHO_KEYS.has(key)) preview.reset();
  };
  const runPreview = () => filter && preview.mutate({ filter, campaign: form.campaign || undefined });
  const grant = async (stepUpCode: string) => {
    if (!filter || cents === null) return;
    try {
      setResult(await create.mutateAsync({ filter, amountCents: cents, reason: form.reason.trim(), campaign: form.campaign, stepUpCode }));
      setConfirming(false);
    } catch {
      // the dialog stays open and shows create.error
    }
  };
  return (
    <div className="space-y-5">
      <form className="grid gap-3 md:grid-cols-2" onSubmit={(event) => { event.preventDefault(); runPreview(); }}>
        <label className="block text-sm text-text-secondary">
          <span>Accounts created before (UTC date)</span>
          <input className={FIELD} type="date" value={form.createdBefore} onChange={(event) => set('createdBefore', event.target.value)} />
        </label>
        <label className="block text-sm text-text-secondary">
          <span>Campaign key</span>
          <input className={`${FIELD} font-mono`} autoComplete="off" value={form.campaign} onChange={(event) => set('campaign', event.target.value.trim())} />
        </label>
        <p className="text-xs text-text-tertiary md:col-span-2">Only active, email-verified, not suspended accounts are reached, each through its own organization.</p>
        <label className="flex items-center gap-2 text-sm text-text-secondary md:col-span-2">
          <input type="checkbox" checked={form.excludeGranted} onChange={(event) => set('excludeGranted', event.target.checked)} />
          <span>Leave out organizations that already hold this campaign</span>
        </label>
        <div className="md:col-span-2"><Button type="submit" variant="secondary" disabled={!filter || preview.isPending}>Preview</Button></div>
      </form>
      {preview.isError && <p role="alert" className="text-sm text-bad-text">{serverErrorMessage(preview.error, 'The preview failed')}</p>}
      {preview.data && <BulkPreviewTable preview={preview.data} />}
      {preview.data && count > 0 && (
        <div className="grid gap-3 md:grid-cols-2">
          <label className="block text-sm text-text-secondary">
            <span>Amount per organization (dollars)</span>
            <input className={FIELD} inputMode="decimal" value={form.amount} onChange={(event) => set('amount', event.target.value)} />
          </label>
          <label className="block text-sm text-text-secondary md:col-span-2">
            <span>Reason</span>
            <textarea className={FIELD} rows={2} maxLength={500} value={form.reason} onChange={(event) => set('reason', event.target.value)} />
          </label>
          {problem && <p className="text-xs text-warn-text md:col-span-2">{problem}</p>}
          <div className="md:col-span-2">
            <Button variant="primary" disabled={problem !== null} onClick={() => { create.reset(); setConfirming(true); }}>Grant to {count.toLocaleString('en-US')} organizations…</Button>
          </div>
        </div>
      )}
      {result && <BulkProgressView progress={result} running={create.isPending} onContinue={() => { create.reset(); setConfirming(true); }} />}
      {confirming && cents !== null && (
        <BulkConfirmDialog
          count={count}
          amountText={dollars(cents * 10_000)}
          campaign={form.campaign}
          busy={create.isPending}
          error={create.error ? serverErrorMessage(create.error, 'The grant failed') : undefined}
          onConfirm={grant}
          onCancel={() => setConfirming(false)}
        />
      )}
    </div>
  );
}
