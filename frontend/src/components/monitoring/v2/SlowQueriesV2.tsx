import { SlowQueriesView, type PageHeaderProps } from '../../../pages/SlowQueriesPage';
import { HeadingShiftProvider } from '../../ui/Heading';
import { PageHeader } from '../../ui/v2/PageParts';

// The statements that take this database the most time. Turning statistics on and resetting them ask first.
function Header({ actions }: PageHeaderProps) {
  return <PageHeader title="Slow queries" description="The statements this database spends the most time on." actions={actions} />;
}

export function SlowQueriesV2() {
  return <HeadingShiftProvider by={2}><SlowQueriesView Header={Header} /></HeadingShiftProvider>;
}
