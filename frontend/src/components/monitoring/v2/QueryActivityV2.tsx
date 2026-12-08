import { QueryActivityView } from '../../../pages/QueryActivityPage';
import { HeadingShiftProvider } from '../../ui/Heading';
import { PageHeader } from '../../ui/v2/PageParts';

function Header() {
  return <PageHeader title="Running queries" description="What this database is doing now: who waits, who blocks, and why a statement is slow." />;
}

export function QueryActivityV2() {
  return <HeadingShiftProvider by={2}><QueryActivityView Header={Header} /></HeadingShiftProvider>;
}
