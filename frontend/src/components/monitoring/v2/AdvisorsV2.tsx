import { AdvisorsView } from '../../../pages/AdvisorsPage';
import { ADVISORS_NOTE } from '../../advisors/ProjectAdvisors';
import { HeadingShiftProvider } from '../../ui/Heading';
import { PageHeader } from '../../ui/v2/PageParts';

// Read-only checks of the database's performance and security.
function Header({ actions }: { readonly actions: React.ReactNode }) {
  return (
    <div className="mb-4">
      <PageHeader title="Advisors" description={ADVISORS_NOTE} actions={actions} />
    </div>
  );
}

export function AdvisorsV2() {
  return <HeadingShiftProvider by={2}><AdvisorsView Header={Header} /></HeadingShiftProvider>;
}
