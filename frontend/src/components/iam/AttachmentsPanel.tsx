import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Button } from '../Button';
import { serverErrorMessage } from '../../utils/serverError';
import type { Attachment, AttachmentChange, Policy } from '../../api/iam';

const FIELD = 'px-2 py-1.5 bg-bg-secondary border border-border-primary rounded text-xs text-text-primary';
const ALL_SCOPE = '*';
const PROJECT_PREFIX = 'project/';

interface Props {
  readonly queryKey: readonly unknown[];
  readonly policies: readonly Policy[];
  readonly load: () => Promise<Attachment[]>;
  readonly attach: (change: AttachmentChange) => Promise<void>;
  readonly detach: (change: AttachmentChange) => Promise<void>;
}

// The server takes a scope as "*" or "project/{id}"; a bare id is refused.
function projectScope(id: string): string {
  const bare = id.trim();
  return bare.startsWith(PROJECT_PREFIX) ? bare : `${PROJECT_PREFIX}${bare}`;
}

function scopeText(scope: string): string {
  return scope === ALL_SCOPE ? 'Whole organization' : scope;
}

// What one member or service account holds, with the controls to attach and detach. The server judges every
// change; a refusal is shown as it words it.
export function AttachmentsPanel({ queryKey, policies, load, attach, detach }: Props) {
  const client = useQueryClient();
  const held = useQuery({ queryKey, queryFn: load });
  const [policy, setPolicy] = useState('');
  const [wholeOrg, setWholeOrg] = useState(true);
  const [projectId, setProjectId] = useState('');
  const [refusal, setRefusal] = useState<string | null>(null);

  const change = useMutation({
    mutationFn: (action: () => Promise<void>) => action(),
    onSuccess: () => client.invalidateQueries({ queryKey }),
    onError: (err) => setRefusal(serverErrorMessage(err, 'The change was not made')),
  });
  const run = (action: () => Promise<void>) => {
    setRefusal(null);
    change.mutate(action);
  };

  const nameOf = (id: string) => policies.find((p) => p.id === id)?.name ?? id;
  const chosen = policy || policies[0]?.id || '';
  const scope = wholeOrg ? ALL_SCOPE : projectId.trim() && projectScope(projectId);

  return (
    <div className="space-y-3" data-testid="attachments">
      {held.isError && <p role="alert" className="text-xs text-red-400">{serverErrorMessage(held.error, 'The policies could not be loaded')}</p>}
      {held.data?.length === 0 && <p className="text-xs text-text-secondary">Holds no policy.</p>}
      <ul className="space-y-1">
        {held.data?.map((one) => (
          <li key={`${one.policy}@${one.scope}`} data-testid="held-row" className="flex items-center gap-2 text-xs">
            <span className="font-medium text-text-primary">{nameOf(one.policy)}</span>
            <span className="text-text-tertiary">{scopeText(one.scope)}</span>
            {one.denyBearing && <span className="px-1.5 rounded bg-red-500/20 text-red-400">deny</span>}
            <Button type="button" variant="secondary" aria-label={`Detach ${nameOf(one.policy)}`}
              onClick={() => run(() => detach({ policy: one.policy, scope: one.scope }))}>Detach</Button>
          </li>
        ))}
      </ul>
      {refusal && <p role="alert" className="text-xs text-red-400">{refusal}</p>}
      <div className="flex flex-wrap items-end gap-2">
        <label className="text-xs text-text-secondary"><span>Policy</span>
          <select aria-label="Policy" value={chosen} onChange={(e) => setPolicy(e.target.value)} className={`${FIELD} block`}>
            {policies.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
          </select>
        </label>
        <label className="text-xs text-text-secondary"><span>Scope</span>
          <select aria-label="Scope" value={wholeOrg ? 'org' : 'project'} onChange={(e) => setWholeOrg(e.target.value === 'org')} className={`${FIELD} block`}>
            <option value="org">Whole organization</option>
            <option value="project">One project</option>
          </select>
        </label>
        {!wholeOrg && (
          <label className="text-xs text-text-secondary"><span>Project id</span>
            <input aria-label="Project id" value={projectId} onChange={(e) => setProjectId(e.target.value)} placeholder="prj-…" className={`${FIELD} block`} />
          </label>
        )}
        <Button type="button" disabled={!chosen || !scope || change.isPending} onClick={() => run(() => attach({ policy: chosen, scope }))}>Attach</Button>
      </div>
    </div>
  );
}
