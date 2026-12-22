import { useState } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQueryClient } from '@tanstack/react-query';
import { deleteOrg, type Org } from '../../api/orgs';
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

// Deleting an organization: refused here while it has projects, and otherwise only after its name is typed.
// The server decides in the end and its refusal is shown as it words it.
export function OrgDangerZone({ org }: { readonly org: Org }) {
  const navigate = useNavigate();
  const client = useQueryClient();
  const instances = useInstances();
  const [typed, setTyped] = useState('');
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const inOrg = (instances.data ?? []).filter((p) => p.orgId === org.id);
  const projects = inOrg.filter((p) => !GONE.has(p.status));
  const waiting = inOrg.filter((p) => GONE.has(p.status));
  const blocked = projects.length > 0 || waiting.length > 0;
  const ready = instances.isSuccess && !blocked && typed === org.name;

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
      <div className="flex max-w-[420px] flex-col gap-1.5">
        <label htmlFor="org-delete-confirm">Type <b>{org.name}</b> to confirm</label>
        <input id="org-delete-confirm" className="inp" disabled={blocked} placeholder={org.name} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" />
      </div>
      {error && <Alert>{error}</Alert>}
      <button type="button" className="dng self-start" disabled={!ready || busy} onClick={() => { void remove(); }}>Delete organization</button>
    </section>
  );
}
