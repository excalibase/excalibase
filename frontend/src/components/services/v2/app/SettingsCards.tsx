import { Link } from 'react-router-dom';
import type { App } from '../../../../api/apps';
import { useRegistryCredentials } from '../../../../api/registryCredentials';
import { internalAddresses } from '../../../../pages/ContainerDetailPage';
import { describeTier } from '../../../containers/appCopy';
import { Section } from '../sections';
import { imageRegistry } from '../add/registryHost';
import { AppAddressLink, HostCertificateBadge } from '../../../containers/AppDomains';
import { useCustomDomainsEnabled } from '../../../../hooks/useDeploymentMode';

// Which saved login a deploy uses: the project's one for the registry the image is on.
export function registryLine(image: string, saved: readonly string[] | undefined): string {
  const host = imageRegistry(image);
  if (!host) return 'Enter the image to see which registry login it uses.';
  if (saved?.includes(host)) return `Pulls from ${host} with the project's saved login.`;
  return `${host} has no saved login: the image is pulled as a public image.`;
}

export function RegistryNote({ projectId, image }: { readonly projectId: string; readonly image: string }) {
  const { data, isLoading } = useRegistryCredentials(projectId);
  if (isLoading) return null;
  return (
    <p className="text-xs text-text-tertiary" data-testid="registry-note">
      {registryLine(image, data)} Logins are kept for the whole project, under <Link to={`/project/${projectId}/containers#registry-credentials`}>Registry credentials</Link>.
    </p>
  );
}

// The size is the project's plan; there is no per-app size to change.
export function ResourcesCard({ app }: { readonly app: App }) {
  const size = describeTier(app.tier);
  return (
    <Section id="app-resources" title="Resources">
      <p className="text-sm text-text-primary">{size.label}: {size.detail}</p>
      <p className="text-xs text-text-tertiary">Set by the project&apos;s plan. Larger sizes are not offered yet; change the plan to change the size.</p>
    </Section>
  );
}

export function AddressCard({ app }: { readonly app: App }) {
  const customDomains = useCustomDomainsEnabled();
  const inside = internalAddresses(app);
  const args = app.args?.join(' ');
  return (
    <Section id="app-address" title="Public address">
      {app.internal ? (
        <p className="text-sm text-text-secondary">An internal service has no public address. This project&apos;s apps reach it by name.</p>
      ) : (
        <p className="flex flex-wrap items-center gap-2 text-sm">
          {app.url ? <AppAddressLink url={app.url} projectId={app.projectId} appId={app.id} /> : <span className="text-text-secondary">No address yet: it appears after the first deploy.</span>}
          {app.url && customDomains && <HostCertificateBadge projectId={app.projectId} appId={app.id} />}
        </p>
      )}
      <dl className="space-y-1 text-sm">
        <div className="flex gap-4"><dt className="w-36 shrink-0 text-text-tertiary">Inside the project</dt><dd data-testid="app-internal-address" className="break-all">{inside}</dd></div>
        {args && <div className="flex gap-4"><dt className="w-36 shrink-0 text-text-tertiary">Arguments</dt><dd className="break-all font-mono text-xs">{args}</dd></div>}
      </dl>
    </Section>
  );
}
