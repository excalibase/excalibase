import { useEffect, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { serverErrorMessage } from '../../utils/serverError';
import { OWNER_POLICY, type Attachment, type AttachmentChange, type Policy } from '../../api/iam';
import { useProjectContainers } from '../../api/projectContainers';
import { listedContainers } from '../../utils/deletionState';

const FIELD = 'inp text-xs';
const ALL_SCOPE = '*';
const PROJECT_PREFIX = 'project/';

export type PolicyVerb = 'attach' | 'detach';

// One Attach or Detach as picked, with what the person holds and the policy it names.
export interface PolicyPick {
  readonly verb: PolicyVerb;
  readonly change: AttachmentChange;
  readonly held: readonly Attachment[];
  readonly policy: Policy | undefined;
}

export interface PanelProps {
  readonly orgId: string;
  // What is held is shown, and nothing can be attached or detached.
  readonly readOnly?: boolean;
  // False for a viewer who is not an Owner: the server takes no change that gives or touches owner access.
  readonly ownerChanges?: boolean;
  // A change to this person is on its way from elsewhere on the page.
  readonly busy?: boolean;
  // Asked before a change is sent; true means the caller has taken it over.
  readonly hold?: (pick: PolicyPick) => boolean;
  // Called after an attach or detach, made or refused, for what else it changes on the page.
  readonly onChanged?: () => void;
  readonly queryKey: readonly unknown[];
  readonly policies: readonly Policy[];
  readonly load: () => Promise<Attachment[]>;
  // held is what the panel showed when the change was picked.
  readonly attach: (change: AttachmentChange, held: readonly Attachment[]) => Promise<void>;
  readonly detach: (change: AttachmentChange, held: readonly Attachment[]) => Promise<void>;
}

function scopeText(scope: string): string {
  return scope === ALL_SCOPE ? 'Whole organization' : scope;
}

interface PickerProps {
  readonly orgId: string;
  readonly value: string;
  readonly onChange: (projectId: string) => void;
  readonly className: string;
}

// The organization's projects, picked by name; the value is the project's id.
function ProjectPicker({ orgId, value, onChange, className }: PickerProps) {
  const { containers, loaded, error } = useProjectContainers();
  const offered = listedContainers(containers).filter((one) => one.orgId === orgId);
  const gone = loaded && value !== '' && !offered.some((one) => one.id === value);
  // A chosen project that left the list is no longer the choice, as the field shows.
  useEffect(() => { if (gone) onChange(''); }, [gone, onChange]);
  if (!loaded && error) return <p role="alert" className="text-xs text-bad-text">{serverErrorMessage(error, 'The projects could not be loaded')}</p>;
  return (
    <label className="text-xs text-text-secondary"><span>Project</span>
      <select aria-label="Project" value={value} onChange={(e) => onChange(e.target.value)} className={className}>
        <option value="">{loaded ? 'Choose a project' : 'Loading projects…'}</option>
        {offered.map((one) => <option key={one.id} value={one.id}>{one.name}</option>)}
      </select>
    </label>
  );
}

// What one member or service account holds, with the controls to attach and detach. The server judges every
// change; a refusal is shown as it words it.
export function AttachmentsPanel({ orgId, readOnly = false, ownerChanges = true, busy, hold, onChanged, queryKey, policies, load, attach, detach }: PanelProps) {
  const client = useQueryClient();
  const held = useQuery({ queryKey, queryFn: load });
  const [policy, setPolicy] = useState('');
  const [wholeOrg, setWholeOrg] = useState(true);
  const [projectId, setProjectId] = useState('');
  const [refusal, setRefusal] = useState<string | null>(null);

  const change = useMutation({
    mutationFn: (action: () => Promise<void>) => action(),
    onSuccess: () => {
      onChanged?.();
      return client.invalidateQueries({ queryKey });
    },
    // A refusal may mean what is shown is old, so it is all read again. Not waited for: the reason shows at once.
    onError: (err) => {
      setRefusal(serverErrorMessage(err, 'The change was not made'));
      onChanged?.();
      void client.invalidateQueries({ queryKey });
    },
  });
  const run = (action: () => Promise<void>) => {
    setRefusal(null);
    change.mutate(action);
  };
  const pick = (verb: PolicyVerb, picked: AttachmentChange) => {
    setRefusal(null);
    const shown = held.data ?? [];
    if (hold?.({ verb, change: picked, held: shown, policy: policies.find((p) => p.id === picked.policy) })) return;
    run(() => (verb === 'attach' ? attach : detach)(picked, shown));
  };

  const nameOf = (id: string) => policies.find((p) => p.id === id)?.name ?? id;
  const offered = ownerChanges ? policies : policies.filter((p) => p.id !== OWNER_POLICY);
  const holdsOwner = !ownerChanges && held.data?.some((one) => one.policy === OWNER_POLICY);
  const locked = readOnly || holdsOwner;
  const chosen = policy || offered[0]?.id || '';
  // The server takes a scope as "*" or "project/{id}"; a bare id is refused.
  const scope = wholeOrg ? ALL_SCOPE : projectId && `${PROJECT_PREFIX}${projectId}`;

  return (
    <div className="space-y-3" data-testid="attachments">
      {held.isError && <p role="alert" className="text-xs text-bad-text">{serverErrorMessage(held.error, 'The policies could not be loaded')}</p>}
      {held.data?.length === 0 && <p className="text-xs text-text-secondary">Holds no policy.</p>}
      <ul className="space-y-1">
        {held.data?.map((one) => (
          <li key={`${one.policy}@${one.scope}`} data-testid="held-row" className="flex items-center gap-2 text-xs">
            <span className="font-medium text-text-primary">{nameOf(one.policy)}</span>
            <span className="text-text-tertiary">{scopeText(one.scope)}</span>
            {one.denyBearing && <span className="px-1.5 rounded bg-bad-surface text-bad-text">deny</span>}
            {!locked && <button type="button" className="btn !min-h-8 !px-2.5 !py-1" aria-label={`Detach ${nameOf(one.policy)}`}
              disabled={busy} onClick={() => pick('detach', { policy: one.policy, scope: one.scope })}>Detach</button>}
          </li>
        ))}
      </ul>
      {refusal && <p role="alert" className="text-xs text-bad-text">{refusal}</p>}
      {!readOnly && holdsOwner && <p className="text-xs text-text-secondary">Only an owner can change somebody who holds owner access.</p>}
      {!locked && <div className="flex flex-wrap items-end gap-2">
        <label className="text-xs text-text-secondary"><span>Policy</span>
          <select aria-label="Policy" value={chosen} onChange={(e) => setPolicy(e.target.value)} className={`${FIELD} block`}>
            {offered.map((p) => <option key={p.id} value={p.id}>{p.name}</option>)}
          </select>
        </label>
        <label className="text-xs text-text-secondary"><span>Scope</span>
          <select aria-label="Scope" value={wholeOrg ? 'org' : 'project'} onChange={(e) => setWholeOrg(e.target.value === 'org')} className={`${FIELD} block`}>
            <option value="org">Whole organization</option>
            <option value="project">One project</option>
          </select>
        </label>
        {!wholeOrg && (
          <ProjectPicker orgId={orgId} value={projectId} onChange={setProjectId} className={`${FIELD} block`} />
        )}
        <button type="button" className="pri" disabled={!chosen || !scope || change.isPending || busy} onClick={() => pick('attach', { policy: chosen, scope })}>Attach</button>
      </div>}
    </div>
  );
}
