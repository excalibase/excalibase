import { useState } from 'react';
import { snapshotExportAction, snapshotExportFields } from '../hooks/useSnapshots';
import { useRouteProjectId } from '../hooks/useRouteProjectId';
import { Download } from 'lucide-react';
import { PageHeader } from '../components/ui/v2/PageParts';
import { useStudioV2 } from '../hooks/useDeploymentMode';

export function SnapshotsPage() {
  const { enabled: v2 } = useStudioV2();
  const projectId = useRouteProjectId();

  const [exportOpts, setExportOpts] = useState({ format: 'custom' as 'custom' | 'plain', schemaOnly: false, dataOnly: false });

  return (
    <div className="max-w-5xl mx-auto space-y-6">
      {v2 && <PageHeader title="Snapshots" description="Download a dump of this database. The platform keeps no copy." />}
      {/* Export options */}
      <div className="bg-surface-card border border-border-primary rounded-xl p-5 space-y-4">
        <div className="flex items-center gap-4 flex-wrap">
          <div className="flex items-center gap-2">
            <label htmlFor="snapshot-format-select" className="text-xs text-text-secondary">Format:</label>
            <select
              id="snapshot-format-select"
              value={exportOpts.format}
              onChange={(e) => setExportOpts({ ...exportOpts, format: e.target.value as 'custom' | 'plain' })}
              className="px-2 py-1.5 bg-bg-secondary border border-border-primary rounded text-text-primary text-sm"
            >
              <option value="custom">Custom (pg_restore)</option>
              <option value="plain">Plain SQL</option>
            </select>
          </div>
          <label className="flex items-center gap-2 text-xs text-text-secondary cursor-pointer">
            <input type="checkbox" checked={exportOpts.schemaOnly} onChange={(e) => setExportOpts({ ...exportOpts, schemaOnly: e.target.checked, dataOnly: false })} className="accent-emerald-500" />
            <span>Schema only</span>
          </label>
          <label className="flex items-center gap-2 text-xs text-text-secondary cursor-pointer">
            <input type="checkbox" checked={exportOpts.dataOnly} onChange={(e) => setExportOpts({ ...exportOpts, dataOnly: e.target.checked, schemaOnly: false })} className="accent-emerald-500" />
            <span>Data only</span>
          </label>
          <form method="post" action={projectId ? snapshotExportAction(projectId) : undefined} className="ml-auto">
            {snapshotExportFields(exportOpts).map(([name, value]) => (
              <input key={name} type="hidden" name={name} value={value} />
            ))}
            <button
              type="submit"
              disabled={!projectId}
              className="inline-flex items-center gap-2 px-4 py-2 bg-accent-primary hover:bg-accent-primary-hover text-white text-sm font-medium rounded-lg transition-colors disabled:opacity-50"
            >
              <Download className="w-4 h-4" />
              Download snapshot
            </button>
          </form>
        </div>
        <p className="text-xs text-text-tertiary">
          The dump streams to your browser as it is made. The platform keeps no copy, so download again whenever you need one.
        </p>
      </div>
    </div>
  );
}
