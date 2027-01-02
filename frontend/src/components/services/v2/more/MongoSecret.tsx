import { useState } from 'react';
import { mongoUserUri, type MongoUserCredential } from '../../../../api/mongoUsers';
import type { ProjectEndpoint } from '../../../../api/projectEndpoint';
import { AppsConnectionNote } from '../../../AppsConnectionNote';
import { caFileName } from '../../../CertificateAuthority';
import { MongoCertificate } from '../../../MongoConnect';

// The Mongo addresses this credential works on: the public one, only while it is answering.
function publicUri(cred: MongoUserCredential, endpoint: ProjectEndpoint | undefined): string | null {
  const mongo = endpoint?.mongo;
  if (!(endpoint?.publicEnabled && endpoint.available && mongo?.available && mongo.port)) return null;
  // The gateway takes TLS only; Require TLS changes Postgres alone (EXC-530).
  const caFile = endpoint.caCertificate ? caFileName(endpoint.projectId) : undefined;
  return mongoUserUri(cred.username, cred.password, endpoint.host, mongo.port, true, caFile);
}

function CopyRow({ label, value }: { readonly label: string; readonly value: string }) {
  const [state, setState] = useState<'idle' | 'done' | 'failed'>('idle');
  const copy = async () => {
    try { await navigator.clipboard.writeText(value); setState('done'); } catch { setState('failed'); }
  };
  return (
    <div>
      <p className="mb-1 text-xs text-text-secondary">{label}</p>
      <div className="flex gap-2">
        <code className="min-w-0 flex-1 break-all rounded-lg border border-border-secondary bg-bg-input px-3 py-2 font-mono text-xs text-text-primary">{value}</code>
        <button type="button" className="btn" aria-label={`Copy ${label.toLowerCase()}`} onClick={() => { void copy(); }}>Copy</button>
      </div>
      <output className="block text-xs empty:hidden">
        {state === 'done' && <span className="text-text-secondary">Copied.</span>}
        {state === 'failed' && <span className="text-bad-text">The browser refused the clipboard; select the text and copy it by hand.</span>}
      </output>
    </div>
  );
}

// The password, shown once. It is not a dialog and nothing closes it but "I have saved it".
export function MongoSecret({ cred, endpoint, hostsApps, onDone }: { readonly cred: MongoUserCredential; readonly endpoint?: ProjectEndpoint; readonly hostsApps: boolean; readonly onDone: () => void }) {
  const uri = publicUri(cred, endpoint);
  return (
    <section aria-label="Just created" data-testid="new-mongo-user" className="mb-3 flex flex-col gap-3 rounded-lg border border-ok-border bg-ok-surface p-4 text-[13px]">
      <p className="font-semibold text-ok-text">Copy the password for {cred.username} now. It will not be shown again.</p>
      <CopyRow label="Password" value={cred.password} />
      {uri && <CopyRow label="Public connection string" value={uri} />}
      {uri && endpoint && <MongoCertificate projectId={endpoint.projectId} pem={endpoint.caCertificate} />}
      {hostsApps && <AppsConnectionNote mongo />}
      <button type="button" className="pri self-start" onClick={onDone}>I have saved it</button>
    </section>
  );
}
