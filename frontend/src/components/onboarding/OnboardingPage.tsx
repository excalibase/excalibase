import { useEffect, useState } from 'react';
import { Link, useParams } from 'react-router-dom';
import { useQueryClient } from '@tanstack/react-query';
import { useProjectCors } from '../../api/projectCors';
import { useSdkKeys } from '../../api/sdkKeys';
import { useApiUrl } from '../../hooks/useDeploymentMode';
import { usePermissionDocument } from '../../hooks/usePermissions';
import { useProjectRole } from '../../hooks/useProjectRole';
import { useInstance } from '../../hooks/useProvisioning';
import { useColumns, useTables } from '../../hooks/useSchemaTables';
import { PAGE_TITLE_CLASS } from '../ui/v2/pageStyles';
import { AccessStep } from './AccessStep';
import { KeyStep } from './KeyStep';
import { OriginStep } from './OriginStep';
import { StepItem } from './StepItem';
import { PLACEHOLDER_KEY, TryIt } from './TryIt';
import { firstTable, onboardingSteps, type StepKey } from './onboardingModel';

const COPY: Record<StepKey, [string, string]> = {
  project: ['Create a project', 'Your database is running.'],
  table: ['Create a table', 'The API is made from your tables.'],
  access: ['Let a role read it through the API', 'Nothing can read a new table until you allow it. The code on the right uses the publishable key, so it reads as anon. anon is anyone: the same read works with no key at all.'],
  key: ['Create a publishable key', 'Safe to ship in a browser. It reaches only what your access rules allow.'],
  origin: ["Allow your site's origin", 'Browsers need your site’s address on the allow list (CORS), e.g. http://localhost:5173.'],
  call: ['Make your first call', 'We tick this when your first request arrives.'],
};
const POLL_MS = 5000;

// The first-API-call checklist: six steps read from what the project already has, and the code to run beside them.
export function OnboardingPage() {
  const { projectId = '' } = useParams<{ projectId: string }>();
  const client = useQueryClient();
  const { canDevelop } = useProjectRole(projectId);
  const project = useInstance(projectId).data;
  const tables = useTables(projectId);
  const permissions = usePermissionDocument(projectId, canDevelop);
  const keys = useSdkKeys(projectId);
  const cors = useProjectCors(projectId);
  const { apiUrl } = useApiUrl();
  const [shown, setShown] = useState<string | null>(null);

  const steps = onboardingSteps({ running: project?.status === 'ACTIVE', tables: tables.data, permissions: permissions.data, keys: keys.data, cors: cors.data });
  const done = steps.filter((step) => step.done).length;
  const doneKey = (key: StepKey) => steps.find((step) => step.key === key)?.done === true;
  const current = steps.find((step) => !step.done)?.key;
  const waiting = doneKey('key') && !doneKey('call');
  const table = firstTable(tables.data);
  const columns = useColumns(projectId, table?.name ?? '', table?.schema);
  const publishable = keys.data?.find((key) => key.keyType === 'publishable');

  useEffect(() => {
    if (!waiting) return;
    const timer = setInterval(() => void client.invalidateQueries({ queryKey: ['sdk-keys', projectId] }), POLL_MS);
    return () => clearInterval(timer);
  }, [waiting, client, projectId]);

  const more = (tables.data?.length ?? 0) - 1;
  const extra = more > 0 ? ` and ${more} more` : '';
  const tableHint = table ? table.name + extra : COPY.table[1];
  const hint = (key: StepKey) => (key === 'table' ? tableHint : COPY[key][1]);
  const body: Partial<Record<StepKey, React.ReactNode>> = {
    table: !table && tables.isSuccess && <Link to={`/project/${projectId}?service=database&tab=data`} className="btn self-start">Open Data</Link>,
    access: <AccessStep projectId={projectId} table={table} doc={permissions.data} canWrite={canDevelop} />,
    key: <KeyStep projectId={projectId} existing={publishable} shown={shown} canWrite={canDevelop} onCreated={setShown} />,
    origin: <OriginStep projectId={projectId} canWrite={canDevelop} />,
  };

  return (
    <main className="mx-auto grid w-full max-w-[940px] grid-cols-1 gap-6 px-5 py-8 lg:grid-cols-[minmax(0,420px)_minmax(0,1fr)]">
      <section aria-label="Getting started" className="flex flex-col gap-3.5">
        <div>
          <h1 className={PAGE_TITLE_CLASS}>Your first API call</h1>
          <p className="mt-1 text-[13px] text-text-tertiary">{project?.projectName || projectId} · {done} of 6 done</p>
        </div>
        <progress aria-label="Setup progress" max={6} value={done} className="h-1.5 w-full appearance-none overflow-hidden rounded-full bg-bg-tertiary [&::-moz-progress-bar]:bg-[#6946e6] [&::-webkit-progress-bar]:bg-bg-tertiary [&::-webkit-progress-value]:bg-[#6946e6]" />
        {!canDevelop && <p className="text-[13px] text-text-secondary">Setting this up needs the developer role on this project. You can follow the progress.</p>}
        <ol className="m-0 flex list-none flex-col gap-2.5 p-0">
          {steps.map((step, index) => (
            <StepItem key={step.key} number={index + 1} title={COPY[step.key][0]} hint={hint(step.key)} done={step.done} current={step.key === current}>
              {body[step.key]}
            </StepItem>
          ))}
        </ol>
        <Link to={`/project/${projectId}`} className="text-[13px] text-accent-primary hover:text-accent-primary-hover">Skip, I'll explore on my own</Link>
      </section>
      {apiUrl ? (
        <TryIt apiUrl={apiUrl} projectId={projectId} table={table?.name} schema={table?.schema} columns={columns.data?.map?.((column) => column.name)} keyValue={shown ?? (publishable ? PLACEHOLDER_KEY : undefined)} keyReady={shown !== null || publishable !== undefined} called={doneKey('call')} />
      ) : (
        <p className="self-start text-[13px] text-text-secondary">This installation does not report its public API address, so no code can be shown. The administrator sets it with PUBLIC_BASE_URL.</p>
      )}
    </main>
  );
}
