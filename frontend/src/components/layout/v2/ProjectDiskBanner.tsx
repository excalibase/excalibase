import { Link } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { AlertTriangle } from 'lucide-react';
import { api } from '../../../api/client';
import type { Alert } from '../../../api/alerts';
import { useProjectIsDocumentDB, useProjectIsMySQL } from '../../../hooks/useDocuments';
import { cn } from '../../../utils/cn';

const TONE = {
  CRITICAL: 'border-red-500/30 bg-red-500/10 text-red-300',
  WARNING: 'border-amber-500/30 bg-amber-500/10 text-amber-300',
} as const;

// The alerts that mean the database's disk is filling or its backup files are not leaving it.
const DISK_LEVEL = 'disk.usage.';
// The database has stopped taking writes: the plain kind, the Free one with its extra gigabyte, a paid
// plan's, and the one our own failed backup uploads caused (EXC-1046).
const READ_ONLY = 'database.readOnly';
const READ_ONLY_UPLOADS = 'database.readOnly.uploads';
const DISK_METRICS = [DISK_LEVEL, 'uploads.', READ_ONLY];
// The alert goes out by mail as it opens, so an open page reads it soon after (EXC-1162).
const REFRESH_MS = 15_000;

const isDiskAlert = (alert: Alert) => !alert.resolved && DISK_METRICS.some((prefix) => alert.metric?.startsWith(prefix));

// disk.usage.90 is level 90; anything else is not a disk level.
const diskLevel = (alert: Alert) => (alert.metric?.startsWith(DISK_LEVEL) ? Number(alert.metric.slice(DISK_LEVEL.length)) : 0);

const isReadOnly = (alert: Alert) => !!alert.metric?.startsWith(READ_ONLY);

// A disk over 90% keeps its 80% alert open, which closes on its own five points under 80. Only the
// highest open level is shown: the two readings are taken at different times and would contradict.
// A read-only database says more than any level, and the levels' advice to delete data is wrong for a
// disk our own uploads filled: with one open, no level is shown.
function highestDiskLevelOnly(alerts: Alert[]) {
  const highest = alerts.some(isReadOnly) ? -1 : Math.max(0, ...alerts.map(diskLevel));
  return alerts.filter((alert) => diskLevel(alert) === 0 || diskLevel(alert) === highest);
}

// The most serious first.
const bySeverity = (a: Alert, b: Alert) => Number(b.severity === 'CRITICAL') - Number(a.severity === 'CRITICAL');

// How to delete data on a read-only database: nothing else can be written, so the statement says so itself.
function WayOut({ projectId }: { readonly projectId: string }) {
  return (
    <span className="basis-full pl-7 text-text-secondary">
      To delete data, start your SQL in the <Link to={`/project/${projectId}/sql`} className="font-medium underline">SQL Editor</Link> with{' '}
      <code className="rounded bg-black/5 dark:bg-black/30 px-1">SET TRANSACTION READ WRITE;</code> DROP and TRUNCATE give the space back at once. Room left by DELETE is looked for
      about every 10 minutes, and not every delete frees enough. The database takes writes again by itself. After you drop or truncate tables, writing can take up to 10
      minutes to come back. After it was opened once this way, it opens again after a DELETE only when
      your data takes less room than at the last opening. Backup files
      waiting to be uploaded can take part of the disk too; that room comes back as they upload. This needs you: nothing is
      deleted for you.
    </span>
  );
}

// A MongoDB client cannot switch the hold off, so SQL is not the way out of a document database. Deletes and drops
// still go through (EXC-1225).
function DocumentWayOut() {
  return (
    <span className="basis-full pl-7 text-text-secondary">
      Adding and changing data is refused until there is room again; reading, exporting, deleting documents and dropping
      collections still work, findOneAndDelete does not. Drop a collection you no longer need (Documents page or MongoDB
      client) to get space back, or make the disk larger in Settings if your plan allows a larger one. After one opening,
      deletes reopen it only if your data takes less room than last time. Dropping collections or a bigger disk always works,
      or write to support. Writes come back by themselves, up to 10 minutes after a drop.
    </span>
  );
}

// MySQL is held by its logins' rights: deleting needs no setting, so there is no statement to start with.
function MySQLWayOut() {
  return (
    <span className="basis-full pl-7 text-text-secondary">
      Adding and changing data is refused until there is room again; reading and exporting still work. Drop or empty (TRUNCATE TABLE)
      whole tables you no longer need, or make the disk larger in Settings if your plan allows a larger one, or write to support. Your MySQL client works as it is, with no setting to change.
      Dropping and emptying are both refused for a table that other tables refer to. DELETE works too, but gives no disk space back. MySQL keeps the
      room inside the table for new rows, so deleting rows may not be enough. A very large DELETE first needs more disk. OPTIMIZE
      TABLE cannot be run while it is read-only. If a table has a
      trigger that writes on delete, drop the trigger first. The database takes writes again by itself. After you drop or empty tables, writing can take up to 10
      minutes to come back.
    </span>
  );
}

// The project-wide warning that its database disk is 80% or 90% full, that the database is read-only, or
// that its backups are not being uploaded, which fills the disk too (EXC-1060). It reads the project's open alerts, the same ones the
// Alerts page lists, and is absent while there are none.
export function ProjectDiskBanner({ projectId }: { readonly projectId: string }) {
  const { data: documentDb } = useProjectIsDocumentDB(projectId);
  const { data: mysql } = useProjectIsMySQL(projectId);
  const alerts = useQuery({
    queryKey: ['alerts', 'project', projectId],
    queryFn: async () => (await api.get<Alert[]>(`/alerts/project/${projectId}`)).data,
    enabled: !!projectId,
    refetchInterval: REFRESH_MS,
    refetchOnWindowFocus: 'always',
  });
  const open = highestDiskLevelOnly((Array.isArray(alerts.data) ? alerts.data : []).filter(isDiskAlert)).sort(bySeverity);
  if (open.length === 0) return null;
  return (
    <div data-testid="project-disk-banner" role="status" className="flex-shrink-0">
      {open.map((alert) => (
        <div key={alert.id} className={cn('flex w-full flex-wrap items-center gap-x-3 gap-y-1 border-b px-4 py-2 text-sm', TONE[alert.severity])}>
          <AlertTriangle className="h-4 w-4 shrink-0" aria-hidden="true" />
          <span className="min-w-0 flex-1">{alert.message}</span>
          <Link to={`/project/${projectId}/monitoring/alerts`} className="font-medium underline">Alerts</Link>
          {isReadOnly(alert) && alert.metric !== READ_ONLY_UPLOADS && (documentDb ? <DocumentWayOut /> : mysql ? <MySQLWayOut /> : <WayOut projectId={projectId} />)}
        </div>
      ))}
    </div>
  );
}
