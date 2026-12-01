import { MetricsPage } from '../../../pages/MetricsPage';
import { HeadingShiftProvider } from '../../ui/Heading';
import { PageHeader } from '../../ui/v2/PageParts';

// CPU, memory, storage and connections of the project's database, with the trend and the metrics endpoint.
export function MetricsV2() {
  return (
    <div className="space-y-4" data-testid="metrics-page">
      <PageHeader title="Metrics" description="How this project's database is using its CPU, memory and connections." />
      <HeadingShiftProvider by={1}><MetricsPage /></HeadingShiftProvider>
    </div>
  );
}
