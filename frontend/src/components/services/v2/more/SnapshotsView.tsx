import { useState } from 'react';
import { snapshotExportAction, snapshotExportFields } from '../../../../hooks/useSnapshots';
import { INPUT_CLASS } from '../../../ui/inputStyles';
import type { DatabaseInstance } from '../../../../types';
import { Field, ViewHead, formCard } from './MoreParts';
import { RoleGate } from '../../../shared/RoleGate';
import { SnapshotLoadHelp } from '../../../SnapshotLoadHelp';

type Format = 'custom' | 'plain';

// A snapshot is a dump streamed to the browser by a form post (the server checks Origin on a post). It is never stored.
export function SnapshotsView({ project }: { readonly project: DatabaseInstance }) {
  const [format, setFormat] = useState<Format>('custom');
  const [schemaOnly, setSchemaOnly] = useState(false);
  const [dataOnly, setDataOnly] = useState(false);
  // A single host has no document export, and a dump without the documents would leave the data out (EXC-1201).
  if (project.documentDb === true && project.deploymentMode === 'docker') {
    return (
      <div data-testid="snapshots-page">
        <ViewHead title="Snapshots" description="Snapshot export is not available for DocumentDB projects. To restore a database, use Backups." />
      </div>
    );
  }
  return (
    <div data-testid="snapshots-page">
      <ViewHead title="Snapshots" description="Download a dump of this database. It leaves out your app's users and sign-in data (the auth schema), database logins and any other database. Scheduled functions and cron jobs are not in it either. The platform keeps no copy." />
      <RoleGate projectId={project.projectId} need="admin" what="downloading a snapshot" className="block">
        <form method="post" action={snapshotExportAction(project.projectId)} className={formCard}>
          {snapshotExportFields({ format, schemaOnly, dataOnly }).map(([name, value]) => <input key={`${name}=${value}`} type="hidden" name={name} value={value} />)}
          <div className="flex flex-wrap items-end gap-4">
            <Field id="snapshot-format" label="Format">
              <select id="snapshot-format" className={`${INPUT_CLASS} !w-auto`} value={format} onChange={(e) => setFormat(e.target.value as Format)}>
                <option value="custom">Custom (pg_restore)</option>
                <option value="plain">Plain SQL</option>
              </select>
            </Field>
            <label className="flex items-center gap-2 pb-2 text-sm text-text-secondary"><input type="checkbox" checked={schemaOnly} onChange={(e) => { setSchemaOnly(e.target.checked); if (e.target.checked) setDataOnly(false); }} />Schema only</label>
            <label className="flex items-center gap-2 pb-2 text-sm text-text-secondary"><input type="checkbox" checked={dataOnly} onChange={(e) => { setDataOnly(e.target.checked); if (e.target.checked) setSchemaOnly(false); }} />Data only</label>
            <button type="submit" className="pri ml-auto">Download snapshot</button>
          </div>
          {project.documentDb !== true && (format === 'custom'
            ? <SnapshotLoadHelp />
            : <p className="text-xs text-text-secondary">To load a snapshot into a new project or your own Postgres, pick Custom: plain SQL is for reading, and stops with errors in a new project.</p>)}
          <p className="text-xs text-text-tertiary">The dump streams to your browser as it is made. The platform keeps no copy, so download again whenever you need one. To restore a database, use Backups: a backup keeps your app&apos;s users and sign-in data.</p>
        </form>
      </RoleGate>
    </div>
  );
}
