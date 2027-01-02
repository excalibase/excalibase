import { useState, type FormEvent } from 'react';
import { useCustomDomainsEnabled } from '../../hooks/useDeploymentMode';
import { BareDomainWarning, SubdomainOnlyNotice } from '../domains/DomainHints';
import { Globe } from 'lucide-react';
import { apiErrorMessage } from '../../api/apps';
import {
  useAddAppDomain,
  useAppDomains,
  useAppHostCertificate,
  useRemoveAppDomain,
  useVerifyAppDomain,
  type AppDomain,
  type DomainStatus,
  type HostCertificate,
} from '../../api/appDomains';
import { inputClass } from './EnvVarEditor';
import { ToneBadge, primaryButton, secondaryButton } from './ContainerBits';
import type { Tone } from './appCopy';
import { RoleGate } from '../shared/RoleGate';

const STATUS: Record<DomainStatus, { label: string; tone: Tone }> = {
  pending: { label: 'Waiting for DNS', tone: 'neutral' },
  issuing: { label: 'Issuing certificate', tone: 'progress' },
  active: { label: 'Live', tone: 'success' },
  issue_failed: { label: 'Certificate failed', tone: 'error' },
  detached: { label: 'Detached', tone: 'error' },
};

const HOST_STATUS: Record<
  Exclude<HostCertificate['status'], 'none'>,
  { label: string; tone: Tone }
> = {
  issuing: STATUS.issuing,
  active: { label: 'HTTPS', tone: 'success' },
  issue_failed: STATUS.issue_failed,
};

// The certificate of the app's own hostname, beside its URL.
export function HostCertificateBadge({
  projectId,
  appId,
}: {
  readonly projectId: string;
  readonly appId: string;
}) {
  const { data } = useAppHostCertificate(projectId, appId);
  if (!data || data.status === 'none') return null;
  const status = HOST_STATUS[data.status];
  return (
    <>
      <ToneBadge label={status.label} tone={status.tone} testId="host-certificate" />
      {data.failureReason && <span className="text-xs text-red-400">{data.failureReason}</span>}
      {data.status === 'issuing' && (
        <span data-testid="host-certificate-wait" className="basis-full text-xs text-text-secondary">
          This address is not ready for HTTPS yet: its certificate is being issued, and this page updates when it is.
        </span>
      )}
    </>
  );
}

// The app's address. While its certificate is being issued a browser would show a
// certificate error, so the address is plain text with the reason until it is ready.
// Without custom domains there is no certificate to ask about and it is a link.
export function AppAddressLink({
  url,
  projectId,
  appId,
  linkClassName,
}: {
  readonly url: string;
  readonly projectId: string;
  readonly appId: string;
  readonly linkClassName?: string;
}) {
  const customDomains = useCustomDomainsEnabled();
  return customDomains
    ? <CertifiedAddress url={url} projectId={projectId} appId={appId} linkClassName={linkClassName} />
    : <AddressLink url={url} className={linkClassName} />;
}

function AddressLink({ url, className }: { readonly url: string; readonly className?: string }) {
  return <a href={url} target="_blank" rel="noreferrer" className={className}>{url}</a>;
}

function CertifiedAddress({ url, projectId, appId, linkClassName }: {
  readonly url: string;
  readonly projectId: string;
  readonly appId: string;
  readonly linkClassName?: string;
}) {
  const { data } = useAppHostCertificate(projectId, appId);
  if (data?.status !== 'issuing') return <AddressLink url={url} className={linkClassName} />;
  return (
    <span data-testid="address-issuing" className="text-text-secondary">
      Certificate being issued: <code>{url}</code> opens once it is ready.
    </span>
  );
}

function DomainRow({
  domain,
  onVerify,
  onRemove,
  busy,
}: {
  readonly domain: AppDomain;
  readonly onVerify: (id: string) => void;
  readonly onRemove: (id: string) => void;
  readonly busy: boolean;
}) {
  const status = STATUS[domain.status];
  return (
    <li className="px-4 py-3 text-sm space-y-1" data-testid={`domain-row-${domain.hostname}`}>
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
        <span className="min-w-0 break-all font-mono text-text-primary">{domain.hostname}</span>
        <span className="flex items-center gap-2">
          <ToneBadge label={status.label} tone={status.tone} />
          {(domain.status === 'pending' || domain.status === 'detached') && (
            <button
              type="button"
              onClick={() => onVerify(domain.id)}
              disabled={busy}
              className={secondaryButton}
              data-testid={`domain-verify-${domain.id}`}
            >
              Verify
            </button>
          )}
          <button
            type="button"
            onClick={() => onRemove(domain.id)}
            disabled={busy}
            className={secondaryButton}
            data-testid={`domain-remove-${domain.id}`}
          >
            Remove
          </button>
        </span>
      </div>
      {domain.status === 'pending' && (
        <p className="text-xs text-text-tertiary">
          {domain.cnameTarget ? (
            <>
              Add a CNAME record for {domain.hostname} pointing at{' '}
              <span className="font-mono text-text-secondary">{domain.cnameTarget}</span>, then verify.
            </>
          ) : (
            'The address to point at could not be read just now. Reload the page in a minute.'
          )}
        </p>
      )}
      {domain.failureReason && <p className="text-xs text-red-400 break-words">{domain.failureReason}</p>}
    </li>
  );
}

export function AppDomains({
  projectId,
  appId,
}: {
  readonly projectId: string;
  readonly appId: string;
}) {
  const { data: domains = [] } = useAppDomains(projectId, appId);
  const add = useAddAppDomain(projectId, appId);
  const verify = useVerifyAppDomain(projectId, appId);
  const remove = useRemoveAppDomain(projectId, appId);
  const [hostname, setHostname] = useState('');
  // Checked only once the field is left or submitted, so a name half typed never warns.
  const [checkedHost, setCheckedHost] = useState('');
  const busy = add.isPending || verify.isPending || remove.isPending;
  const error = add.error ?? verify.error ?? remove.error;

  const submit = (event: FormEvent) => {
    event.preventDefault();
    setCheckedHost(hostname);
    add.mutate(hostname.trim(), { onSuccess: () => setHostname('') });
  };

  return (
    <section className="space-y-2" data-testid="app-domains">
      <h4 className="text-sm font-semibold text-text-primary flex items-center gap-2">
        <Globe className="w-4 h-4" /> Custom domains
      </h4>
      <RoleGate projectId={projectId} need="developer" what="changing domains" className="block space-y-3">
        {domains.length > 0 && (
          <ul className="bg-surface-card border border-border-primary rounded-lg divide-y divide-border-primary">
            {domains.map((domain) => (
              <DomainRow
                key={domain.id}
                domain={domain}
                busy={busy}
                onVerify={(id) => verify.mutate(id)}
                onRemove={(id) => remove.mutate(id)}
              />
            ))}
          </ul>
        )}
        <SubdomainOnlyNotice testId="domain-subdomain-only" />
        <form onSubmit={submit} className="flex gap-2">
          <input
            aria-label="Domain"
            placeholder="shop.example.com"
            value={hostname}
            onChange={(event) => {
              setHostname(event.target.value);
              setCheckedHost('');
            }}
            onBlur={() => setCheckedHost(hostname)}
            className={`${inputClass} min-w-0`}
            data-testid="domain-input"
          />
          <button
            type="submit"
            disabled={busy || !hostname.trim()}
            className={primaryButton}
            data-testid="domain-add"
          >
            Add
          </button>
        </form>
      </RoleGate>
      <BareDomainWarning
        hostname={checkedHost}
        onUse={(suggested) => {
          setHostname(suggested);
          setCheckedHost('');
        }}
        testId="domain-bare-warning"
      />
      {error && (
        <div role="alert" className="text-sm text-red-400">
          {apiErrorMessage(error, 'The domain could not be changed')}
        </div>
      )}
    </section>
  );
}
