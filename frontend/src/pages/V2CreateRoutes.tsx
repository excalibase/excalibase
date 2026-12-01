import { lazy, Suspense } from 'react';
import type { ComponentType } from 'react';
import { useStudioV2 } from '../hooks/useDeploymentMode';
import { ProvisionPage } from './ProvisionPage';
import { AddDatabasePage } from './AddDatabasePage';
import { ContainerFormPage } from './ContainerFormPage';
import { SiteFormPage } from './SiteFormPage';

const NewProjectV2 = lazy(() => import('../components/create/v2/NewProjectV2').then((m) => ({ default: m.NewProjectV2 })));
const AddDatabaseV2 = lazy(() => import('../components/create/v2/AddDatabaseV2').then((m) => ({ default: m.AddDatabaseV2 })));
const NewContainerV2 = lazy(() => import('../components/create/v2/NewContainerV2').then((m) => ({ default: m.NewContainerV2 })));
const NewSiteV2 = lazy(() => import('../components/create/v2/NewSiteV2').then((m) => ({ default: m.NewSiteV2 })));

// A create form with a Studio v2 version: the flag picks which one the route shows.
function flagged(V1: ComponentType, V2: ComponentType) {
  return function FlaggedRoute() {
    const { enabled } = useStudioV2();
    return enabled ? <Suspense fallback={null}><V2 /></Suspense> : <V1 />;
  };
}

export const NewProjectRoute = flagged(ProvisionPage, NewProjectV2);
export const AddDatabaseRoute = flagged(AddDatabasePage, AddDatabaseV2);
export const NewContainerRoute = flagged(ContainerFormPage, NewContainerV2);
export const NewSiteRoute = flagged(SiteFormPage, NewSiteV2);
