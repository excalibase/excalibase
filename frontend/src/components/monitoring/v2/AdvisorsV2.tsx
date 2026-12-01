import { AdvisorsView } from '../../../pages/AdvisorsPage';
import { PageHeader } from '../../ui/v2/PageParts';

// Read-only checks of the database's performance and security.
function Header({ actions }: { readonly actions: React.ReactNode }) {
  return (
    <div className="mb-3">
      <PageHeader title="Advisors" description="Checks of this database's performance and security." actions={actions} />
    </div>
  );
}

export function AdvisorsV2() {
  return <AdvisorsView Header={Header} />;
}
