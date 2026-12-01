import { ADD_DATABASE_NOTE, AddDatabasePage } from '../../../pages/AddDatabasePage';
import { PageHeader } from '../../ui/v2/PageParts';

// Adds the database to a project created without one.
export function AddDatabaseV2() {
  return (
    <div className="mx-auto max-w-3xl space-y-6">
      <PageHeader title="Add a database" description={ADD_DATABASE_NOTE} />
      <AddDatabasePage headless />
    </div>
  );
}
