import { lazy } from 'react';
import { AddServiceRoute } from './V2PanelRedirects';

const NewProjectV2 = lazy(() => import('../components/create/v2/NewProjectV2').then((m) => ({ default: m.NewProjectV2 })));
const NewSiteV2 = lazy(() => import('../components/create/v2/NewSiteV2').then((m) => ({ default: m.NewSiteV2 })));

export const NewProjectRoute = NewProjectV2;
// The Add service dialog of the services canvas replaces the database and container forms.
export const AddDatabaseRoute = () => <AddServiceRoute kind="database" />;
export const NewContainerRoute = () => <AddServiceRoute kind="app" />;
export const NewSiteRoute = NewSiteV2;
