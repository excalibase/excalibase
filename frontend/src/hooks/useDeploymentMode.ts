import { useQuery } from '@tanstack/react-query';
import { api } from '../api/client';

export type DeploymentMode = 'selfhosted' | 'cloud';

// Features that ship dark and are turned on per installation (EXC-554).
export type Feature =
  // The features the server reports from its own settings (what it is set up to run), and the owner-held ones.
  | 'logdrains'
  | 'hostmetrics'
  | 'maintenanceupdates'
  | 'appgitbuilds'
  | 'dbguard'
  | 'dbisolate'
  | 'dbipv6'
  // S3 access keys: file storage and the gateway's public address are set (EXC-1075).
  | 's3'
  // Server-rendered sites: sites are on and an outbound Worker filters their egress (EXC-1107).
  | 'sitesserver'
  // Metered installs (EXC-918).
  | 'creditburn'
  // The credit ledger: the sign-up credit, the balance and the statement (EXC-866).
  | 'credits'
  // Unverified accounts cannot run containers until they verify with GitHub (EXC-899).
  | 'limitedtrial'
  // The plan is a CPU/RAM/disk budget every growth step is held to (EXC-901).
  | 'planbudget'
  // SSH tunnels to databases through the platform's bastion (EXC-966).
  | 'sshbastion';

interface ConfigResponse {
  deploymentMode: DeploymentMode;
  appHosting?: boolean;
  // Static frontend hosting: on only where SITES_ENABLED and a Cloudflare account are set (EXC-353).
  sites?: boolean;
  customDomains?: boolean;
  // Sites may take custom domains: the Cloudflare zone is set up for them (EXC-614).
  siteCustomDomains?: boolean;
  // Git builds of sites are switched on (EXC-354); single-host builds only with FEATURE_SINGLEHOSTBUILDS (EXC-671), else refuses by name.
  siteGitBuilds?: boolean;
  // New MySQL projects may be created here: Kubernetes with the MySQL operator, or a single host (EXC-902).
  mysql?: boolean;
  features?: Partial<Record<Feature, boolean>>;
  // The credit terms a sign-up can accept; present only while credits are on (EXC-866).
  credits?: { termsVersion: string; termsUrl?: string; billingStartsAt?: string };
  // The public API base the SDK, REST and GraphQL calls go to.
  apiUrl?: string;
  // Where the operator console is also served (EXC-757); absent when it is not.
  adminHost?: string;
  // Where a customer writes to add credit or appeal; the server's SUPPORT_EMAIL.
  supportEmail?: string;
  // False when the server has the console switched off (a cloud install with no admin host).
  adminConsole?: boolean;
  // A Docker/Podman single-host install: one copy of each database (ADR 0038).
  singleHost?: boolean;
  // Whether new databases may be serverless here: the server's answer, from its warm pool and a waker clients can reach (EXC-996).
  serverless?: boolean;
  // Whether the operator set up the help assistant (EXC-1190).
  helpBot?: boolean;
  // False when this install runs no function runtime (a single host without one, EXC-965).
  functions?: boolean;
  // False when this install has no file storage: its routes are not mounted.
  storage?: boolean;
  // The longest standby an app may ask for after a blue-green switch, in minutes (EXC-918).
  standbyMaxMinutes?: number;
}

function useStudioConfig() {
  return useQuery<ConfigResponse>({
    queryKey: ['config'],
    queryFn: async () => {
      const { data } = await api.get<ConfigResponse>('/config');
      return data;
    },
    staleTime: Infinity, // mode doesn't change at runtime
  });
}

const DEFAULT_STANDBY_MAX_MINUTES = 60;

// The longest standby the install allows; an older server names none, so the built-in maximum applies.
export function useStandbyMaxMinutes(): number {
  const { data } = useStudioConfig();
  return data?.standbyMaxMinutes ?? DEFAULT_STANDBY_MAX_MINUTES;
}

// Functions are offered until the server says it runs no runtime, so an older server keeps its page.
export function useFunctionsOffered(): { offered: boolean; isLoading: boolean } {
  const { data, isLoading } = useStudioConfig();
  return { offered: data?.functions !== false, isLoading };
}

// File storage is offered until the server says it has none, so an older server keeps its page.
export function useStorageOffered(): { offered: boolean; isLoading: boolean } {
  const { data, isLoading } = useStudioConfig();
  return { offered: data?.storage !== false, isLoading };
}

// Whether this is a single-host install, from the server's own mode.
export function useServerlessOffered(): boolean {
  const { data } = useStudioConfig();
  return data?.serverless === true;
}

// The same, with whether the answer is in: a read an install does not offer must wait for it, not guess.
export function useSingleHostState(): { singleHost: boolean; isLoading: boolean } {
  const { data, isLoading } = useStudioConfig();
  return { singleHost: data?.singleHost === true, isLoading };
}

export function useSingleHost(): boolean {
  const { data } = useStudioConfig();
  return data?.singleHost === true;
}

// Whether people may create and delete organizations here: a cloud install only. A self-hosted one has the one
// organization it was set up with, and its server refuses both with 405 (the server's own IsCloud), so Studio offers
// neither. Not offered until the config says so.
export function useOrgLifecycle(): { offered: boolean; isLoading: boolean } {
  const { data, isLoading } = useStudioConfig();
  return { offered: data?.deploymentMode === 'cloud', isLoading };
}

export function useDeploymentMode(): DeploymentMode {
  const { data } = useStudioConfig();
  return data?.deploymentMode ?? 'selfhosted';
}

// Off until the server says otherwise, so Studio never links to a route the
// server has not mounted.
export function useAppHostingEnabled(): { enabled: boolean; isLoading: boolean } {
  const { data, isLoading } = useStudioConfig();
  return { enabled: data?.appHosting === true, isLoading };
}

// Off until the server reports sites, so prod and installs without Cloudflare never show the tab.
export function useSitesEnabled(): { enabled: boolean; isLoading: boolean } {
  const { data, isLoading } = useStudioConfig();
  return { enabled: data?.sites === true, isLoading };
}

// Off until the server reports a zone set up for site custom domains.
export function useSiteCustomDomainsEnabled(): { enabled: boolean; isLoading: boolean } {
  const { data, isLoading } = useStudioConfig();
  return { enabled: data?.siteCustomDomains === true, isLoading };
}

// Off until the server switches git builds on (SITES_GIT_BUILDS_ENABLED).
export function useSiteGitBuildsEnabled(): boolean {
  const { data } = useStudioConfig();
  return data?.siteGitBuilds === true;
}

// Off until the server says it creates MySQL projects, so no card is offered for an engine it lacks.
export function useMySQLOffered(): boolean {
  const { data } = useStudioConfig();
  return data?.mysql === true;
}

// Off unless the server has an ACME issuer for custom domains.
export function useCustomDomainsEnabled(): boolean {
  const { data } = useStudioConfig();
  return data?.customDomains === true;
}

// Undefined unless credits are on, so the sign-up form shows no credit box on installs without them.
export function useCreditTerms(): { termsVersion: string; termsUrl?: string } | undefined {
  const { data } = useStudioConfig();
  return data?.credits;
}

// The date usage billing begins and the terms to read, while the server announces one (CREDITS_BILLING_STARTS_AT).
export function useBillingStart(): { startsAt: string | undefined; termsUrl: string | undefined } {
  const { data } = useStudioConfig();
  return { startsAt: data?.credits?.billingStartsAt || undefined, termsUrl: data?.credits?.termsUrl || undefined };
}

// Off until the server says it has the help assistant.
export function useHelpBotOffered(): boolean {
  const { data } = useStudioConfig();
  return data?.helpBot === true;
}

// Undefined until the server answers or when it names no address.
export function useSupportEmail(): string | undefined {
  const { data } = useStudioConfig();
  return data?.supportEmail || undefined;
}

// Off until the server says the feature is on, so Studio never shows a
// page whose calls the server answers with 404.
export function useFeatureEnabled(feature: Feature): { enabled: boolean; isLoading: boolean } {
  const { data, isLoading } = useStudioConfig();
  return { enabled: data?.features?.[feature] === true, isLoading };
}

// True until the server's first answer: a layout that depends on the config waits for it. A failed request is
// retried each time a page mounts, and the retry must not put a spinner over a page that already settled.
export function useConfigLoading(): boolean {
  const { isLoading, errorUpdateCount } = useStudioConfig();
  return isLoading && errorUpdateCount === 0;
}

// Every feature the server reports on; empty until it answers.
export function useFeatures(): Partial<Record<Feature, boolean>> {
  const { data } = useStudioConfig();
  return data?.features ?? {};
}

export function isSelfHosted(mode: DeploymentMode): boolean {
  return mode === 'selfhosted';
}

export function isCloud(mode: DeploymentMode): boolean {
  return mode === 'cloud';
}

// The public API base for connect snippets; undefined when the server names none.
export function useApiUrl(): { apiUrl: string | undefined; isLoading: boolean } {
  const { data, isLoading } = useStudioConfig();
  const apiUrl = data?.apiUrl?.trim();
  return { apiUrl: apiUrl || undefined, isLoading };
}

// useIsAdminHost is true on the hostname the operator console is served at, so
// the root page there is the console and not a customer's dashboard.
export function useIsAdminHost(currentHost: string = globalThis.location?.hostname ?? ''): boolean {
  const { data } = useStudioConfig();
  const adminHost = data?.adminHost?.trim().toLowerCase();
  return !!adminHost && currentHost.toLowerCase() === adminHost;
}

// AdminRouteRule says whether the console's pages may be shown on this host:
// with an admin host configured they are served there and nowhere else, so any
// other host gets the page a missing route gets (EXC-757).
export type AdminRouteRule = 'loading' | 'allowed' | 'refused';

export function useAdminRouteRule(currentHost: string = globalThis.location?.hostname ?? ''): AdminRouteRule {
  const { data, isLoading } = useStudioConfig();
  if (isLoading) return 'loading';
  if (data?.adminConsole === false) return 'refused';
  const adminHost = data?.adminHost?.trim().toLowerCase();
  if (!adminHost) return 'allowed';
  return currentHost.toLowerCase() === adminHost ? 'allowed' : 'refused';
}
