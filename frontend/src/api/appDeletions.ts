import type { QueryClient, QueryKey } from '@tanstack/react-query';
import { useVariableDrafts } from '../components/services/v2/app/variableDrafts';
import { parseInstant } from '../utils/instant';
import type { App } from './apps';
import { takeOut, takeOutOfProject } from './projectContainers';

// A deletion the server accepted waits up to three minutes behind a running deploy, and the app reads ACTIVE until
// then. The page remembers it in the query cache, which drops what nobody watches after five minutes, so it ends by itself.
const deletionKey = (projectId: string, appId: string) => ['app-deletion', projectId, appId] as const;

const DELETING = 'DELETING';
const failedSince = (app: App, acceptedAt: string): boolean =>
  app.lifecycleFailure?.operation === 'deletion' && parseInstant(app.lifecycleFailure.at) >= parseInstant(acceptedAt);

// An app on its way out, as a list shows it: the failure of an earlier try is not this one's.
const leaving = (app: App): App => ({ ...app, status: DELETING, lifecycleFailure: undefined });

export const noteDeletion = (qc: QueryClient, listKey: QueryKey, projectId: string, appId: string, acceptedAt: string): void => {
  qc.setQueryData(deletionKey(projectId, appId), acceptedAt);
  qc.setQueryData<App[]>(listKey, (held) => held?.map((app) => (app.id === appId ? leaving(app) : app)));
};

const DELETION_POLL_MS = 5000;
const isBeingDeleted = (app: App): boolean => app.status === DELETING && app.lifecycleFailure?.operation !== 'deletion';
const watched = (qc: QueryClient, queryKey: QueryKey): boolean =>
  qc.getQueryCache().findAll({ queryKey }).some((query) => query.getObserversCount() > 0);

// How often the list is read: only while an app is being deleted whose own card does not follow it.
export const deletionPoll = (qc: QueryClient, apps: readonly App[] | undefined, cardKey: (appId: string) => QueryKey): number | false =>
  apps?.some((app) => isBeingDeleted(app) && !watched(qc, cardKey(app.id))) ? DELETION_POLL_MS : false;

// The server's list as the page holds it. An app that was being deleted and is not listed any more is gone everywhere.
export function withDeletions(qc: QueryClient, projectId: string, held: readonly App[] | undefined, listed: App[]): App[] {
  for (const app of held ?? []) {
    if (app.status !== DELETING || listed.some(({ id }) => id === app.id)) continue;
    useVariableDrafts.getState().forget(projectId, app.id);
    void takeOutOfProject(qc, 'app', app.id);
  }
  return listed.map((app) => {
    const acceptedAt = qc.getQueryData<string>(deletionKey(projectId, app.id));
    return acceptedAt === undefined || failedSince(app, acceptedAt) ? app : leaving(app);
  });
}

export const forgetApp = (qc: QueryClient, listKey: QueryKey, appId: string) => Promise.all([
  takeOut<App[]>(qc, listKey, (held) => held.filter(({ id }) => id !== appId)),
  takeOutOfProject(qc, 'app', appId),
]);
