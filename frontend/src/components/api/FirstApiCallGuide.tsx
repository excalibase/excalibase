import { Link } from 'react-router-dom';
import { CheckCircle2, Circle } from 'lucide-react';
import { useProjectCors } from '../../api/projectCors';
import { useSdkKeys } from '../../api/sdkKeys';
import { usePermissionDocument } from '../../hooks/usePermissions';
import { useProjectRole } from '../../hooks/useProjectRole';

interface Step {
  readonly title: string;
  readonly hint: string;
  readonly to: string;
  readonly link: string;
  readonly done: boolean;
}

function Mark({ done }: { readonly done: boolean }) {
  return done ? (
    <>
      <CheckCircle2 className="mt-0.5 h-5 w-5 shrink-0 text-green-500" aria-hidden="true" />
      <span className="sr-only">Done</span>
    </>
  ) : (
    <>
      <Circle className="mt-0.5 h-5 w-5 shrink-0 text-text-tertiary" aria-hidden="true" />
      <span className="sr-only">To do</span>
    </>
  );
}

// What each step needs is read from calls the pages already make; a read that fails leaves its step open.
function useSteps(projectId: string): Step[] {
  const { canDevelop } = useProjectRole(projectId);
  const permissions = usePermissionDocument(projectId, canDevelop);
  const keys = useSdkKeys(projectId);
  const cors = useProjectCors(projectId);
  const base = `/project/${projectId}`;
  return [
    {
      title: 'Create a table and allow a role to read it',
      hint: 'A table the API cannot read answers with nothing.',
      to: `${base}/database/tables`, link: 'Open Tables',
      done: permissions.data?.tables?.some((t) => t.select) === true,
    },
    {
      title: 'Create a publishable key',
      hint: 'It is safe in your front end.',
      to: `${base}/api-keys`, link: 'Open API Keys',
      done: keys.data?.some((key) => key.keyType === 'publishable') === true,
    },
    {
      title: "Allow your site's origin (CORS)",
      hint: 'A browser app is refused until its address is listed.',
      to: `${base}/settings`, link: 'Open Settings',
      done: cors.data?.allowWildcard === true || (cors.data?.allowedOrigins?.length ?? 0) > 0,
    },
  ];
}

// The three things a first browser API call needs, each ticked when the project already has it.
export function FirstApiCallGuide({ projectId }: { readonly projectId: string }) {
  const steps = useSteps(projectId);
  const complete = steps.every((step) => step.done);
  return (
    <section aria-labelledby="first-call-title" data-testid="first-api-call-guide" className="rounded-xl border border-border-primary bg-surface-card p-5">
      <h2 id="first-call-title" className="text-sm font-semibold text-text-primary">Make your first API call</h2>
      {complete && <p className="mt-1 text-sm text-green-500">All three are done: your project is ready for your first API call.</p>}
      <ol className="mt-3 space-y-3">
        {steps.map((step) => (
          <li key={step.title} className="flex items-start gap-3">
            <Mark done={step.done} />
            <div className="min-w-0 flex-1">
              <p className="text-sm font-medium text-text-primary">{step.title}</p>
              <p className="text-xs text-text-secondary">{step.hint}</p>
            </div>
            <Link to={step.to} className="shrink-0 text-sm font-medium text-accent-primary hover:text-accent-primary-hover">{step.link}</Link>
          </li>
        ))}
      </ol>
    </section>
  );
}
