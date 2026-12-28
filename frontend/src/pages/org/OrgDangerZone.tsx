import { useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { deleteOrg, listOrgMembers, type Org, type OrgMember } from '../../api/orgs';
import { useAuthStore } from '../../stores/auth-store';
import { membersKey } from './useOrgMembers';
import { useInstances } from '../../hooks/useProvisioning';
import { serverErrorMessage } from '../../utils/serverError';
import { GONE } from '../usage/usageModel';
import { Alert } from '../../components/ui/v2/PageParts';
import { parseInstant } from '../../utils/instant';
import type { DatabaseInstance } from '../../types';

const dayOf = (iso?: string): string => {
  if (!iso) return '';
  const date = new Date(parseInstant(iso));
  return Number.isNaN(date.getTime()) ? '' : date.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' });
};

const ProjectLinks = ({ projects }: { readonly projects: readonly DatabaseInstance[] }) => (
  <>
    {projects.map((p, i) => (
      <span key={p.projectId}>{i > 0 && ', '}<Link to={`/project/${p.projectId}`} className="text-purple-400 hover:text-purple-300">{p.projectName || p.projectId}</Link>{p.deletionDueAt && dayOf(p.deletionDueAt) && ` (${dayOf(p.deletionDueAt)})`}</span>
    ))}
  </>
);

// The projects already deleted still hold the organization until their 7 days pass: the server refuses until then.
function WaitingProjects({ projects }: { readonly projects: readonly DatabaseInstance[] }) {
  const dates = projects.map((p) => p.deletionDueAt).filter((d): d is string => Boolean(d) && dayOf(d) !== '');
  const last = dates.length === projects.length ? dates.map((d) => new Date(parseInstant(d))).sort((a, b) => b.getTime() - a.getTime())[0] : undefined;
  const after = last ? last.toLocaleDateString(undefined, { year: 'numeric', month: 'short', day: 'numeric' }) : 'they are removed';
  return (
    <div data-testid="org-delete-waiting" className="rounded-lg border border-border-primary bg-bg-secondary px-3 py-2.5">
      <b>{projects.length} {projects.length === 1 ? 'project' : 'projects'} being deleted</b>
      <p className="mt-1 text-text-secondary">
        Already deleted, removed for good on the date shown: <ProjectLinks projects={projects} />. Wait for it: you can delete this organization after {after}.
      </p>
    </div>
  );
}

const NAMED = 5;

// Read anew each time the zone opens: an answer from before can miss somebody who joined since, and deleting takes
// their access. A key of its own, nothing counts while a read is out, and a read left unfinished is cancelled.
function useMembersNow(orgId: string) {
  const query = useQuery({
    queryKey: [...membersKey(orgId), 'before-delete'],
    queryFn: ({ signal }) => listOrgMembers(orgId, signal),
    staleTime: 0,
    networkMode: 'always', // offline, a read would wait and leave the earlier answer standing
  });
  // The reader is a member, so an answer with nobody in it is not one.
  const members = query.isSuccess && !query.isFetching && query.data?.length ? query.data : undefined;
  return { members, reading: query.isFetching, retry: () => { void query.refetch(); } };
}

function WhoLosesAccess({ members, reading, retry }: ReturnType<typeof useMembersNow>) {
  const userId = useAuthStore((s) => s.user?.id);
  if (reading) return <output className="text-text-secondary">Reading who else is a member…</output>;
  if (!members) {
    return (
      <div className="flex flex-col items-start gap-2">
        <Alert>The members could not be read, so it is not known who else loses access. Delete stays off until they are read.</Alert>
        <button type="button" className="btn" onClick={retry}>Try again</button>
      </div>
    );
  }
  return <p data-testid="org-delete-members" className="break-words">{lossSentence(members.filter((m) => m.userId !== userId))}</p>;
}

function lossSentence(others: readonly OrgMember[]): string {
  if (others.length === 0) return 'You are the only member, so nobody else loses access.';
  const names = others.slice(0, NAMED).map((m) => m.email || m.username || m.userId).join(', ');
  const more = others.length > NAMED ? ` and ${others.length - NAMED} more` : '';
  const who = others.length === 1 ? '1 other person loses access' : `${others.length} other people lose access`;
  return `${who}: ${names}${more}.`;
}

// Deleting an organization: refused here while it has projects, and otherwise only after its name is typed.
// The server decides in the end and its refusal is shown as it words it.
export function OrgDangerZone({ org }: { readonly org: Org }) {
  const navigate = useNavigate();
  const client = useQueryClient();
  const instances = useInstances();
  const membership = useMembersNow(org.id);
  const [typed, setTyped] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const inOrg = (instances.data ?? []).filter((p) => p.orgId === org.id);
  const projects = inOrg.filter((p) => !GONE.has(p.status));
  const waiting = inOrg.filter((p) => GONE.has(p.status));
  const blocked = projects.length > 0 || waiting.length > 0;
  const ready = instances.isSuccess && membership.members !== undefined && !blocked && typed === org.name;

  const remove = async () => {
    setBusy(true);
    setError(null);
    try {
      await deleteOrg(org.id);
      void client.invalidateQueries({ queryKey: ['orgs'] });
      void client.invalidateQueries({ queryKey: ['my-orgs'] });
      navigate('/orgs');
    } catch (err) {
      setError(serverErrorMessage(err, 'The organization was not deleted'));
      setBusy(false);
    }
  };

  return (
    <section aria-label="Danger zone" className="flex flex-col gap-3 rounded-[10px] border border-[#6b2a2a] bg-surface-card p-4 text-[13px]">
      <h2 className="text-[15px] font-semibold text-bad-text">Danger zone</h2>
      {blocked && <b>This organization cannot be deleted yet.</b>}
      {projects.length > 0 && (
        <div data-testid="org-delete-first" className="rounded-lg border border-bad-border bg-bad-surface px-3 py-2.5">
          <p className="text-text-secondary">
            Delete these first: <ProjectLinks projects={projects} />
            . Deleting an organization would remove every project, database and backup in it, so we refuse until none are left. Delete the projects first, then come back.
          </p>
        </div>
      )}
      {waiting.length > 0 && <WaitingProjects projects={waiting} />}
      <p className="text-text-secondary">This cannot be undone, and your account will not get a new free organization afterwards.</p>
      <WhoLosesAccess {...membership} />
      <div className="flex max-w-[420px] flex-col gap-1.5">
        <label htmlFor="org-delete-confirm">Type <b>{org.name}</b> to confirm</label>
        <input id="org-delete-confirm" className="inp" disabled={blocked} placeholder={org.name} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" />
      </div>
      {error && <Alert>{error}</Alert>}
      <button type="button" className="dng self-start" disabled={!ready || busy} onClick={() => { void remove(); }}>Delete organization</button>
    </section>
  );
}
