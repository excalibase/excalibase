import type { ProjectEndpoint } from '../../../../api/projectEndpoint';
import { CertificateAuthority, caFileName } from '../../../CertificateAuthority';
import { ConnectCard, Note } from './ConnectCard';
import { CopyButton } from './CopyRow';

function CodeBlock({ name, text }: { readonly name: string; readonly text: string }) {
  return (
    <div className="space-y-1">
      <div className="flex items-center justify-between gap-2">
        <span className="text-xs text-text-tertiary">{name}</span>
        <CopyButton value={text} label={`Copy ${name}`} />
      </div>
      <pre className="overflow-x-auto rounded-md border border-border-secondary bg-bg-input px-2 py-1.5 text-xs">{text}</pre>
    </div>
  );
}

// What Prisma and Drizzle need from this project, word for word as the control plane sends it
// (EXC-1371). Nothing is shown until the public port answers.
export function MigrationToolsCard({ endpoint }: { readonly endpoint?: ProjectEndpoint }) {
  const tools = endpoint?.migrationTools;
  if (!endpoint || !tools) return null;
  return (
    <ConnectCard title="Prisma and Drizzle">
      <CodeBlock name=".env lines" text={tools.env} />
      <Note>Put your password in place of &lt;password&gt;.</Note>
      {tools.needsCa && (
        <div className="space-y-2">
          <Note>Save the certificate authority as {caFileName(endpoint.projectId)} beside your project files.</Note>
          <CertificateAuthority projectId={endpoint.projectId} pem={endpoint.caCertificate} />
        </div>
      )}
      {tools.warnings.map((warning) => (
        <p key={warning} className="rounded-md border border-warn-border bg-warn-surface px-2 py-1.5 text-xs text-warn-text">{warning}</p>
      ))}
      <CodeBlock name="commands to take a Studio table into your migrations" text={tools.baseline} />
      <details>
        <summary className="cursor-pointer text-xs text-text-secondary">Config files</summary>
        <div className="mt-2 space-y-2">
          <CodeBlock name="prisma.config.ts" text={tools.prismaConfig} />
          <CodeBlock name="drizzle.config.ts" text={tools.drizzleConfig} />
        </div>
      </details>
    </ConnectCard>
  );
}
