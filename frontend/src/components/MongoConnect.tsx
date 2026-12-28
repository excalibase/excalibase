import { mongoClientLines } from '../utils/mongoClientLines';
import { CertificateAuthority, caFileName } from './CertificateAuthority';
import { CommandBlock } from './sshkeys/CommandBlock';

// The download and the name the address expects it under. Nothing where no certificate is offered.
export function MongoCertificate({ projectId, pem }: { readonly projectId: string; readonly pem: string }) {
  if (!pem) return null;
  return (
    <div className="space-y-2">
      <p className="text-xs text-text-tertiary">
        Save the certificate authority as <code className="break-all">{caFileName(projectId)}</code> in the folder you connect from.
      </p>
      <CertificateAuthority projectId={projectId} pem={pem} />
    </div>
  );
}

export function MongoClientLines({ uri }: { readonly uri: string }) {
  return (
    <div className="space-y-2">
      {mongoClientLines(uri).map(({ name, code, file }) => (
        <div key={name}>
          <p className="mb-1 text-xs text-text-tertiary">{name}</p>
          <CommandBlock command={code} label={`${name} line`} testId={`conn-mongo-line-${name}`} />
          {file && <p className="mt-1 text-xs text-text-tertiary">Save this in a file ending in <code>{file}</code>.</p>}
        </div>
      ))}
    </div>
  );
}
