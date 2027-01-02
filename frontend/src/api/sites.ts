import { useEffect } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';
import { takeOut, takeOutOfProject } from './projectContainers';
import { PUBLISH_TIMEOUT_MS } from './requestLimits';
import { parseInstant } from '../utils/instant';

// Sites (EXC-353): a project's built frontend, uploaded and served from the CDN.
export interface Site {
  id: string;
  projectId: string;
  name: string;
  hostname: string;
  // Unknown paths answer /index.html instead of the nearest 404.html.
  spaFallback: boolean;
  // Fixed at creation; a server site renders on the edge (EXC-661).
  kind?: 'static' | 'server';
  liveDeployId?: string;
  createdBy: string;
  createdAt: string;
  updatedAt: string;
  url: string;
}

export type SiteDeployStatus = 'PENDING' | 'SUCCEEDED' | 'FAILED';

export interface SiteDeploy {
  id: string;
  siteId: string;
  projectId: string;
  status: SiteDeployStatus;
  fileCount: number;
  totalBytes: number;
  // The routing this deploy was published with; a rollback brings it back.
  spaFallback: boolean;
  label?: string;
  failureReason?: string;
  createdBy: string;
  // The deployer's username; absent once their account is gone.
  createdByName?: string;
  // The deploy token CI made it with, if any (EXC-620).
  deployTokenId?: string;
  deployTokenName?: string;
  createdAt: string;
  finishedAt?: string;
  live: boolean;
}

// What the project's plan lets its sites hold (EXC-620).
export interface SiteLimits {
  maxSites: number;
  maxDeployBytes: number;
  maxFiles: number;
  maxFileBytes: number;
  maxDeploysPerHour: number;
  maxCustomDomains: number;
}

// A CI credential that can only deploy one site and read its deploys.
export interface DeployToken {
  id: string;
  siteId: string;
  projectId: string;
  name: string;
  tokenPrefix: string;
  createdBy: string;
  createdAt: string;
  // At most a year after it was made, and never past the access token that made it.
  expiresAt: string;
  lastUsedAt?: string;
  // On the list only: false once the creator lost the Developer role or was
  // deactivated, the same check the deploy route runs.
  creatorCanDeploy?: boolean;
}

export const DEFAULT_DEPLOY_TOKEN_DAYS = 90;
export const DEPLOY_TOKEN_EXPIRY_DAYS = [7, 30, 90, 180, 365] as const;

// The raw token is in the create answer only; it is never shown again.
export interface IssuedDeployToken extends DeployToken {
  token: string;
}

export interface SiteInput {
  name: string;
  spaFallback: boolean;
  // Absent creates a static site; the server only takes `server` while sitesserver is on.
  kind?: 'static' | 'server';
}

// The server may hold a deploy for up to 15 minutes while the CDN publishes it.

const sitesBase = (projectId: string) => `/projects/${projectId}/sites`;
const siteBase = (projectId: string, siteId: string) => `${sitesBase(projectId)}/${siteId}`;
const sitesKey = (projectId: string) => ['sites', projectId] as const;
const siteKey = (projectId: string, siteId: string) => ['sites', projectId, siteId] as const;
const deploysKey = (projectId: string, siteId: string) =>
  ['sites', projectId, siteId, 'deploys'] as const;
const limitsKey = (projectId: string) => ['site-limits', projectId] as const;
const tokensKey = (projectId: string, siteId: string) =>
  ['site-tokens', projectId, siteId] as const;

export const listSites = async (projectId: string): Promise<Site[]> =>
  (await api.get<Site[]>(`${sitesBase(projectId)}/`)).data;

export const getSite = async (projectId: string, siteId: string): Promise<Site> =>
  (await api.get<Site>(siteBase(projectId, siteId))).data;

export const createSite = async (projectId: string, input: SiteInput): Promise<Site> =>
  (await api.post<Site>(`${sitesBase(projectId)}/`, input)).data;

export const setSpaFallback = async (
  projectId: string,
  siteId: string,
  spaFallback: boolean,
): Promise<Site> => (await api.patch<Site>(siteBase(projectId, siteId), { spaFallback })).data;

export const deleteSite = async (projectId: string, siteId: string): Promise<void> => {
  await api.delete(siteBase(projectId, siteId));
};

export const listSiteDeploys = async (projectId: string, siteId: string): Promise<SiteDeploy[]> => {
  const { data } = await api.get<SiteDeploy[]>(`${siteBase(projectId, siteId)}/deploys`);
  return [...data].sort((a, b) => parseInstant(b.createdAt) - parseInstant(a.createdAt));
};

// The archive is the raw body, as `curl --data-binary @dist.tgz` sends it.
export const deploySite = async (
  projectId: string,
  siteId: string,
  archive: Blob,
): Promise<SiteDeploy> =>
  (
    await api.post<SiteDeploy>(`${siteBase(projectId, siteId)}/deploy`, archive, {
      headers: {
        'Content-Type':
          archive.type === 'application/gzip' ? 'application/gzip' : 'application/octet-stream',
      },
      timeout: PUBLISH_TIMEOUT_MS,
    })
  ).data;

export const rollbackSite = async (
  projectId: string,
  siteId: string,
  deployId: string,
): Promise<Site> =>
  (
    await api.post<Site>(`${siteBase(projectId, siteId)}/deploys/${deployId}/rollback`, undefined, {
      timeout: PUBLISH_TIMEOUT_MS,
    })
  ).data;

export const getSiteLimits = async (projectId: string): Promise<SiteLimits> =>
  (await api.get<SiteLimits>(`${sitesBase(projectId)}/limits`)).data;

export const listDeployTokens = async (projectId: string, siteId: string): Promise<DeployToken[]> =>
  (await api.get<DeployToken[]>(`${siteBase(projectId, siteId)}/tokens`)).data;

export const createDeployToken = async (
  projectId: string,
  siteId: string,
  name: string,
  expiresInDays: number = DEFAULT_DEPLOY_TOKEN_DAYS,
): Promise<IssuedDeployToken> =>
  (
    await api.post<IssuedDeployToken>(`${siteBase(projectId, siteId)}/tokens`, {
      name,
      expiresInDays,
    })
  ).data;

export const revokeDeployToken = async (
  projectId: string,
  siteId: string,
  tokenId: string,
): Promise<void> => {
  await api.delete(`${siteBase(projectId, siteId)}/tokens/${tokenId}`);
};

export const useSiteLimits = (projectId: string) =>
  useQuery({
    queryKey: limitsKey(projectId),
    queryFn: () => getSiteLimits(projectId),
    enabled: !!projectId,
  });

export const useDeployTokens = (projectId: string, siteId: string, enabled = true) =>
  useQuery({
    queryKey: tokensKey(projectId, siteId),
    queryFn: () => listDeployTokens(projectId, siteId),
    enabled: enabled && !!projectId && !!siteId,
  });

export const useCreateDeployToken = (projectId: string, siteId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: ({ name, expiresInDays }: { name: string; expiresInDays: number }) =>
      createDeployToken(projectId, siteId, name, expiresInDays),
    onSettled: () => qc.invalidateQueries({ queryKey: tokensKey(projectId, siteId) }),
  });
};

export const useRevokeDeployToken = (projectId: string, siteId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (tokenId: string) => revokeDeployToken(projectId, siteId, tokenId),
    onSettled: () => qc.invalidateQueries({ queryKey: tokensKey(projectId, siteId) }),
  });
};

export const useSites = (projectId: string, enabled = true) =>
  useQuery({
    queryKey: sitesKey(projectId),
    queryFn: () => listSites(projectId),
    enabled: !!projectId && enabled,
  });

export const useSite = (projectId: string, siteId: string) =>
  useQuery({
    queryKey: siteKey(projectId, siteId),
    queryFn: () => getSite(projectId, siteId),
    enabled: !!projectId && !!siteId,
  });

export const useSiteDeploys = (projectId: string, siteId: string) =>
  useQuery({
    queryKey: deploysKey(projectId, siteId),
    queryFn: () => listSiteDeploys(projectId, siteId),
    enabled: !!projectId && !!siteId,
  });

export const useCreateSite = (projectId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (input: SiteInput) => createSite(projectId, input),
    onSettled: () => qc.invalidateQueries({ queryKey: sitesKey(projectId) }),
  });
};

// A deploy or rollback moves the live deploy, so the site and its history are read again.
const useSiteChange = <T>(
  projectId: string,
  change: (input: T) => Promise<unknown>,
) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: change,
    // The list too: the card of a site reads its live deploy from there.
    onSettled: () => qc.invalidateQueries({ queryKey: sitesKey(projectId) }),
  });
};

export const useDeploySite = (projectId: string, siteId: string) =>
  useSiteChange(projectId, (archive: Blob) => deploySite(projectId, siteId, archive));

export const useRollbackSite = (projectId: string, siteId: string) =>
  useSiteChange(projectId, (deployId: string) => rollbackSite(projectId, siteId, deployId));

export const useSetSpaFallback = (projectId: string, siteId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: (spaFallback: boolean) => setSpaFallback(projectId, siteId, spaFallback),
    onSuccess: (site) => qc.setQueryData(siteKey(projectId, siteId), site),
  });
};

export const useDeleteSite = (projectId: string, siteId: string) => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: () => deleteSite(projectId, siteId),
    onSuccess: () => {
      qc.removeQueries({ queryKey: siteKey(projectId, siteId) });
      return Promise.all([
        takeOut<Site[]>(qc, sitesKey(projectId), (held) => held.filter((s) => s.id !== siteId)),
        takeOutOfProject(qc, 'site', siteId),
      ]);
    },
  });
};

// Reads the site and its deploys again whenever the caller is shown: a build may have ended while nobody looked (EXC-354).
export const useRereadSitesWhenShown = (projectId: string) => {
  const qc = useQueryClient();
  useEffect(() => {
    void qc.invalidateQueries({ queryKey: sitesKey(projectId) }, { cancelRefetch: false });
  }, [qc, projectId]);
};
