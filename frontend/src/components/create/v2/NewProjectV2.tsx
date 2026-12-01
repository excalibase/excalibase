import { ProvisionPage } from '../../../pages/ProvisionPage';
import { PageHeader } from '../../ui/v2/PageParts';

// A project in an organization, with or without a database. The form and its request are the v1 page's.
export function NewProjectV2() {
  return (
    <div className="mx-auto max-w-3xl space-y-6">
      <PageHeader title="New project" description="Choose an organization and what the project starts with. Its plan sets the size." />
      <ProvisionPage />
    </div>
  );
}
