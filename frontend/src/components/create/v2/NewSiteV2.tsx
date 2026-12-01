import { NEW_SITE_NOTE, SiteFormPage } from '../../../pages/SiteFormPage';
import { PageHeader } from '../../ui/v2/PageParts';

// A static or server-rendered site. The name rule, kinds and role check are the v1 form's.
export function NewSiteV2() {
  return (
    <div className="space-y-4">
      <PageHeader title="New site" description={NEW_SITE_NOTE} />
      <SiteFormPage headless />
    </div>
  );
}
