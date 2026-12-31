// One alert as GET /alerts/project/{id} sends it. `timestamp` is when it
// fired; an alert is either open or `resolved`.
export interface Alert {
  id: string;
  projectId: string;
  severity: 'WARNING' | 'CRITICAL';
  message: string;
  metric?: string;
  value?: number;
  threshold?: number;
  timestamp: string | null;
  resolved: boolean;
  // When it closed; absent while it is open, and for alerts that closed before the time was kept.
  resolvedAt?: string | null;
  // The database's name, so a page never shows the project id.
  projectName?: string;
}

// What the customer reads for an alert's metric key. A key not listed here reads "Other", never the raw key.
export function alertName(metric: string | undefined): string {
  if (!metric) return 'Other';
  if (metric === 'cpuUsagePercent') return 'CPU';
  if (metric === 'memoryUsagePercent') return 'Memory';
  if (metric === 'connectionsUsagePercent' || metric === 'connectionsHeldByStrangers') return 'Connections';
  if (metric === 'databaseMemoryRestart') return 'Database restarted, out of memory';
  if (metric.startsWith('disk.usage.') || metric.startsWith('database.readOnly')) return 'Disk';
  if (metric.startsWith('uploads.')) return 'Backups';
  if (metric.startsWith('mail.')) return 'Email';
  return 'Other';
}
