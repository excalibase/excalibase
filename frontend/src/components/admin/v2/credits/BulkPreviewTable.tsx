import type { BulkPreview } from '../../../../api/creditBulk';

const SHOWN = 10;

// How many organizations the filter reaches, and the first few with their owners.
export function BulkPreviewTable({ preview }: { readonly preview: BulkPreview }) {
  const rows = preview.rows.slice(0, SHOWN);
  return (
    <section aria-label="Preview" className="space-y-2">
      <p className="text-sm" data-testid="bulk-preview-count">
        <span className="text-2xl font-semibold tabular-nums">{preview.count.toLocaleString('en-US')}</span>{' '}
        {preview.count === 1 ? 'organization matches' : 'organizations match'}
      </p>
      {rows.length > 0 && (
        <div className="overflow-x-auto rounded-xl border border-border-primary bg-surface-card">
          <table className="w-full text-left text-sm">
            <thead className="text-xs uppercase tracking-wide text-text-tertiary"><tr><th className="p-2">Organization</th><th className="p-2">Owner</th></tr></thead>
            <tbody>
              {rows.map((row) => (
                <tr key={row.orgId} className="border-t border-border-primary">
                  <td className="p-2 font-mono text-xs">{row.orgId}</td><td className="p-2">{row.ownerEmail}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
      {preview.count > rows.length && <p className="text-xs text-text-tertiary">Showing the first {rows.length} of {preview.count.toLocaleString('en-US')}.</p>}
    </section>
  );
}
