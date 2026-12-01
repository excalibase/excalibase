import { LogExplorerBody } from '../../../pages/LogExplorerPage';
import { PageHeader } from '../../ui/v2/PageParts';

// The project's database logs, searchable over a time range, and where they are sent on.
export function LogsV2() {
  return (
    <div className="space-y-4" data-testid="log-explorer-page">
      <PageHeader title="Logs" description="Recent output of this project's database." />
      <LogExplorerBody />
    </div>
  );
}
