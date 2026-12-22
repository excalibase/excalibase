import { Link } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { AlertTriangle } from 'lucide-react';
import { api } from '../../../api/client';
import type { Alert } from '../../../api/alerts';
import { cn } from '../../../utils/cn';

const TONE = {
  CRITICAL: 'border-red-500/30 bg-red-500/10 text-red-300',
  WARNING: 'border-amber-500/30 bg-amber-500/10 text-amber-300',
} as const;

// The alerts that mean the database's disk is filling or its backup files are not leaving it.
const DISK_LEVEL = 'disk.usage.';
const DISK_METRICS = [DISK_LEVEL, 'uploads.'];
// The alert goes out by mail as it opens, so an open page reads it soon after (EXC-1162).
const REFRESH_MS = 15_000;

const isDiskAlert = (alert: Alert) => !alert.resolved && DISK_METRICS.some((prefix) => alert.metric?.startsWith(prefix));

// disk.usage.90 is level 90; anything else is not a disk level.
const diskLevel = (alert: Alert) => (alert.metric?.startsWith(DISK_LEVEL) ? Number(alert.metric.slice(DISK_LEVEL.length)) : 0);

// A disk over 90% keeps its 80% alert open, which closes on its own five points under 80. Only the
// highest open level is shown: the two readings are taken at different times and would contradict.
function highestDiskLevelOnly(alerts: Alert[]) {
  const highest = Math.max(0, ...alerts.map(diskLevel));
  return alerts.filter((alert) => diskLevel(alert) === 0 || diskLevel(alert) === highest);
}

// The most serious first.
const bySeverity = (a: Alert, b: Alert) => Number(b.severity === 'CRITICAL') - Number(a.severity === 'CRITICAL');

// The project-wide warning that its database disk is 80% or 90% full, or that its backups are not being
// uploaded, which fills the disk too (EXC-1060). It reads the project's open alerts, the same ones the
// Alerts page lists, and is absent while there are none.
export function ProjectDiskBanner({ projectId }: { readonly projectId: string }) {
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
        </div>
      ))}
    </div>
  );
}
