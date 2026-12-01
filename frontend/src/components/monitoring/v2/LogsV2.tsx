import { LogExplorerBody } from '../../../pages/LogExplorerPage';
import { HeadingShiftProvider } from '../../ui/Heading';
import { PageHeader } from '../../ui/v2/PageParts';

// The project's database logs, searchable over a time range, and where they are sent on.
export function LogsV2() {
  return (
    <div className="space-y-4" data-testid="log-explorer-page">
      <PageHeader title="Logs" description="Recent output of this project's database." />
      <HeadingShiftProvider by={1}><LogExplorerBody /></HeadingShiftProvider>
    </div>
  );
}
