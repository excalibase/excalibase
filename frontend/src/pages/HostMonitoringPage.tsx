import { useState } from 'react';
import { AdminReadFailed } from '../components/admin/AdminReadFailed';
import { PAGE_TITLE_CLASS } from '../components/ui/v2/pageStyles';
import { LoadingRows } from '../components/project/v2/ProjectPage';
import { Navigate } from 'react-router-dom';
import { useAuthStore } from '../stores/auth-store';
import { useHostMonitoring, useMonitoredContainers } from '../hooks/useMonitoring';
import type { MonitoringRange } from '../api/monitoring';
import { RangePicker } from '../components/monitoring/RangePicker';
import { HostCards } from '../components/monitoring/HostCards';
import { HostCharts } from '../components/monitoring/HostCharts';
import { ContainersTable } from '../components/monitoring/ContainersTable';
import { AlertSettingsCard } from '../components/monitoring/AlertSettingsCard';
import { formatInstant } from '../utils/instant';

const PLATFORM_ADMIN_ROLES = new Set(['platform_admin', 'platform_operator']);

function Loading({ label }: { readonly label: string }) {
  return (
    <LoadingRows label={label} />
  );
}

function HostSection({ range }: { readonly range: MonitoringRange }) {
  const { data, isLoading, isError, error, refetch } = useHostMonitoring(range);
  if (isLoading) return <Loading label="Fetching host metrics..." />;
  if (isError || !data) {
    return <AdminReadFailed what="Host metrics" error={error} onRetry={() => { void refetch(); }} />;
  }
  return (
    <>
      {data.current ? (
        <HostCards sample={data.current} />
      ) : (
        <div className="text-center py-12 text-text-secondary">No host sample yet.</div>
      )}
      {data.points.length > 0 && <HostCharts points={data.points} range={range} />}
    </>
  );
}

function ContainersSection({ range }: { readonly range: MonitoringRange }) {
  const { data, isLoading, isError, error, refetch } = useMonitoredContainers();
  let body: React.ReactNode;
  if (isLoading) {
    body = (
      <LoadingRows label="Loading containers" />
    );
  } else if (isError || !data) {
    body = <div className="p-4"><AdminReadFailed what="Containers" error={error} onRetry={() => { void refetch(); }} /></div>;
  } else {
    body = <ContainersTable containers={data.containers} range={range} />;
  }
  return (
    <div className="bg-surface-card border border-border-primary rounded-xl overflow-hidden">
      <div className="px-6 py-4 border-b border-border-primary flex items-center justify-between">
        <h2 className="text-lg font-semibold">Containers</h2>
        {data?.timestamp && (
          <span className="text-xs text-text-tertiary">
            sampled {formatInstant(data.timestamp, 'time')}
          </span>
        )}
      </div>
      {body}
    </div>
  );
}

// The single host running a Docker/Podman install: its own figures, every
// container on it, and the alerts that watch them (EXC-670).
export function HostMonitoringPage() {
  const user = useAuthStore((s) => s.user);
  const [range, setRange] = useState<MonitoringRange>('1h');
  if (user == null || !PLATFORM_ADMIN_ROLES.has(user.role)) {
    return <Navigate to="/" replace />;
  }
  return (
    <div className="max-w-7xl mx-auto space-y-6">
      <div className="flex items-center justify-between gap-4 flex-wrap">
        <div>
          <h1 className={PAGE_TITLE_CLASS}>Host</h1>
          <p className="text-sm text-text-secondary">
            CPU, memory, disk, network and containers of this host, sampled every minute.
          </p>
        </div>
        <RangePicker value={range} onChange={setRange} />
      </div>
      <HostSection range={range} />
      <ContainersSection range={range} />
      <AlertSettingsCard canMutate={user.role === 'platform_admin'} />
    </div>
  );
}
