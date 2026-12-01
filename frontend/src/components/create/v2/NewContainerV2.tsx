import { ContainerFormPage, NEW_CONTAINER_NOTE } from '../../../pages/ContainerFormPage';
import { PageHeader } from '../../ui/v2/PageParts';

// An image, its port and variables. Hosting being off, trust checks and partial saves are the v1 form's.
export function NewContainerV2() {
  return (
    <div className="space-y-4">
      <PageHeader title="New container" description={NEW_CONTAINER_NOTE} />
      <ContainerFormPage headless />
    </div>
  );
}
