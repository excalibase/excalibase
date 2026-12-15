import { lazy } from 'react';
import { flagged } from './flagged';
import { ProvisionPage } from './ProvisionPage';
import { AddDatabasePage } from './AddDatabasePage';
import { ContainerFormPage } from './ContainerFormPage';
import { SiteFormPage } from './SiteFormPage';
import { AddServiceRoute } from './V2PanelRedirects';

const NewProjectV2 = lazy(() => import('../components/create/v2/NewProjectV2').then((m) => ({ default: m.NewProjectV2 })));
const NewSiteV2 = lazy(() => import('../components/create/v2/NewSiteV2').then((m) => ({ default: m.NewSiteV2 })));

export const NewProjectRoute = flagged(ProvisionPage, NewProjectV2);
// The Add service dialog of the services canvas replaces these two forms when studio_v2 is on.
export const AddDatabaseRoute = () => <AddServiceRoute kind="database" V1={AddDatabasePage} />;
export const NewContainerRoute = () => <AddServiceRoute kind="app" V1={ContainerFormPage} />;
export const NewSiteRoute = flagged(SiteFormPage, NewSiteV2);
