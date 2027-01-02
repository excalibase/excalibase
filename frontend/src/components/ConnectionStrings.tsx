import { Loader2 } from 'lucide-react';
import { useCredentials } from '../hooks/useProvisioning';
import type { ProjectEndpoint } from '../api/projectEndpoint';
import type { CredentialsResponse } from '../types';
import { SshTunnelNote } from './SshTunnelNote';
import { CertificateAuthority, CertificateHowTo, caFileName } from './CertificateAuthority';
import { MongoCertificate, MongoClientLines } from './MongoConnect';
import { mongoAddress } from '../api/mongoUsers';
import { NOT_REACHABLE, StringRow, publicLabel, publicTarget, userinfo, postgresUri, type SectionProps, type Target } from './ConnectionParts';
import { ResetPasswordButton } from './ResetPasswordButton';
import { useHostsApps } from '../hooks/useHostsApps';
import { MySQLSection } from './MySQLConnection';
import { AppsConnectionNote } from './AppsConnectionNote';
import { ReadOnlyLoginCard } from './ReadOnlyLoginCard';
import { useProjectRead } from '../hooks/useProjectGate';

interface ConnectionStringsProps {
  readonly projectId: string;
  // Whether this project's image carries DocumentDB, so Mongo clients have
  // something to talk to. A project without it gets no Mongo section at all.
  readonly documentDb: boolean;
  // The project's database endpoint, as the control plane reports it.
  readonly endpoint?: ProjectEndpoint;
  // Set when the page already shows the MongoDB string above this block: it is
  // not repeated here, and what is left is named as the PostgreSQL way.
  readonly mongoShownAbove?: boolean;
}

// A DocumentDB project is one database, one credential, two protocols. The
// username and password work with psql and with a Mongo driver alike; the
// password is never stored, so every string carries a placeholder for it.

// The shape the control plane renders and the gateway was proven to accept.
// TLS is spelled the way a driver reads it — `tls`, never libpq's `sslmode`.
// retryWrites=false: a driver sends a write again after a lost connection and
// the gateway does not notice the repeat.
// directConnection: the gateway is one server, and topology discovery would
// follow a member address only the cluster can reach.
// The gateway takes TLS only; Require TLS changes Postgres alone (EXC-530).
function mongoUri(credentials: CredentialsResponse, target: { host: string; port: number | string }, caFile?: string): string {
  return mongoAddress(userinfo(credentials.username), target.host, target.port, true, caFile);
}

// mongoPublicTarget is the public Mongo port. The gateway waits for the
// database and creates its user before it answers, so this stays null — and
// the page says so — while Postgres is already usable.
function mongoPublicTarget(endpoint?: ProjectEndpoint): Target | null {
  const external = publicTarget(endpoint);
  const mongo = endpoint?.mongo;
  if (!external || !mongo?.available || !mongo.port) return null;
  return { host: external.host, port: mongo.port };
}

const PATTERN_TARGET = { host: '[host]', port: '[port]' };

function CredentialField({ testId, label, value }: { readonly testId: string; readonly label: string; readonly value: string }) {
  return (
    <div>
      <div className="text-xs text-text-tertiary mb-1">{label}</div>
      <code
        data-testid={testId}
        className="block bg-bg-tertiary border border-border-primary rounded px-3 py-2 text-xs font-mono text-text-primary break-all"
      >
        {value}
      </code>
    </div>
  );
}

function PostgresSection({ projectId, credentials, endpoint, hostsApps, title }: SectionProps & { readonly title: string }) {
  const external = publicTarget(endpoint);

  return (
    <div className="space-y-2" data-testid="conn-postgres-section">
      <h5 className="text-sm font-medium text-text-primary">{title}</h5>
      {hostsApps && <AppsConnectionNote />}
      {external ? (
        <StringRow testId="conn-postgres-public" label={publicLabel(endpoint)} value={postgresUri(credentials.username, external, credentials.databaseName, endpoint)} />
      ) : (
        !hostsApps && <p className="text-xs text-text-tertiary" data-testid="conn-postgres-public-absent">{NOT_REACHABLE}</p>
      )}
      {external && endpoint?.singleHost && <SshTunnelNote port={external.port} />}
      {!endpoint?.singleHost && external && endpoint?.requireTls && endpoint.caCertificate && <CertificateHowTo projectId={projectId} />}
      {!endpoint?.singleHost && external && <CertificateAuthority projectId={projectId} pem={endpoint?.caCertificate ?? ''} />}
    </div>
  );
}

// The MongoDB string of a DocumentDB project. While there is no address to
// dial, its shape is shown with nothing to copy.
export function MongoStrings({ projectId, endpoint, credentials, hostsApps }: SectionProps) {
  const external = mongoPublicTarget(endpoint);
  const pem = endpoint?.caCertificate ?? '';
  const uri = external ? mongoUri(credentials, external, pem ? caFileName(projectId) : undefined) : '';

  return (
    <>
      {hostsApps && <AppsConnectionNote mongo />}
      {external && <StringRow testId="conn-mongo-public" label={publicLabel(endpoint)} value={uri} />}
      {external && endpoint?.singleHost && <SshTunnelNote port={external.port} />}
      {external && <MongoCertificate projectId={projectId} pem={pem} />}
      {external && <MongoClientLines uri={uri} />}
      {!external && endpoint && (endpoint.publicEnabled || !hostsApps) && (
        <p className="text-xs text-text-tertiary" data-testid="conn-mongo-unavailable">
          {endpoint.publicEnabled
            ? 'This project carries DocumentDB, but its MongoDB endpoint is not answering yet — it starts after the database and creates its user first. The PostgreSQL endpoint already works, and both speak to the same database with the same credential.'
            : NOT_REACHABLE}
        </p>
      )}
      {!external && (
        <code className="block break-all text-xs font-mono text-text-tertiary" data-testid="conn-mongo-pattern">
          {mongoUri(credentials, PATTERN_TARGET)}
        </code>
      )}
    </>
  );
}

function MongoSection(props: SectionProps) {
  return (
    <div className="border-t border-border-primary pt-4 space-y-2" data-testid="conn-mongo-section">
      <h5 className="text-sm font-medium text-text-primary">MongoDB (DocumentDB)</h5>
      <MongoStrings {...props} />
    </div>
  );
}

// ConnectionStrings shows the project's one credential and, beside it, the
// strings a client pastes: PostgreSQL always, MongoDB only on a project whose
// image carries DocumentDB.
export function ConnectionStrings({ projectId, documentDb, endpoint, mongoShownAbove = false }: ConnectionStringsProps) {
  const { data: credentials, isPending, error } = useCredentials(projectId);
  const hostsApps = useHostsApps(projectId);
  const read = useProjectRead(projectId, 'admin');

  if (read.blocked) return null;
  if (isPending) {
    return (
      <div className="flex items-center justify-center py-8">
        <Loader2 className="w-6 h-6 animate-spin text-accent-primary-hover" />
      </div>
    );
  }
  if (error || !credentials) {
    return (
      <div className="rounded-lg border border-color-error bg-red-900/20 p-4">
        <p className="text-color-error text-sm">Connection details could not be loaded.</p>
      </div>
    );
  }

  const sectionProps = { projectId, credentials, endpoint, hostsApps };

  return (
    <div className="rounded-lg border border-border-primary bg-surface-card p-4 space-y-4" data-testid="connection-strings">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div>
          <h4 className="text-sm font-medium text-text-primary">Connect</h4>
          <p className="text-xs text-text-tertiary mt-1">
            One database, one credential. {documentDb ? 'The same username and password works with psql and with a Mongo driver.' : ''}
          </p>
        </div>
        <ResetPasswordButton projectId={projectId} />
      </div>

      <div className="grid grid-cols-2 gap-3">
        <CredentialField testId="conn-username" label="Username" value={credentials.username} />
        <div>
          <div className="text-xs text-text-tertiary mb-1">Password</div>
          <p className="text-xs text-text-secondary" data-testid="conn-password-note">
            The password is shown once, when you create the database or reset it, and is not stored. Reset password to get new credentials.
          </p>
        </div>
      </div>

      <ReadOnlyLoginCard projectId={projectId} readerUsername={credentials.readerUsername} engine={credentials.engine} />

      {credentials.engine === 'mysql' ? (
        <MySQLSection {...sectionProps} />
      ) : (
        <>
          <PostgresSection {...sectionProps} title={mongoShownAbove ? 'PostgreSQL way (the same data, with psql)' : 'PostgreSQL'} />
          {documentDb && !mongoShownAbove && <MongoSection {...sectionProps} />}
        </>
      )}
    </div>
  );
}
