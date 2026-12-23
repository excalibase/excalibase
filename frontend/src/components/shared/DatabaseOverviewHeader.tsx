import { useState } from 'react';
import { Link } from 'react-router-dom';
import { ChevronDown, ChevronRight, Terminal } from 'lucide-react';
import type { DatabaseInstance } from '../../types';
import { engineLabel } from '../../utils/engine';
import { PAGE_TITLE_CLASS } from '../ui/v2/pageStyles';
import { StageTimeline } from './StageTimeline';
import { StatusBadge } from './StatusBadge';

// The project's own name leads; the id is the secondary line beside what the database is.
export function DatabaseOverviewHeader({ instance }: { readonly instance: DatabaseInstance }) {
  const name = instance.projectName?.trim() || instance.projectId;
  return (
    <header className="flex flex-wrap items-start justify-between gap-3">
      <div className="min-w-0">
        <div className="flex items-center gap-3">
          <h1 className={PAGE_TITLE_CLASS}>{name}</h1>
          <StatusBadge status={instance.databaseState ?? instance.status} stage={instance.currentStage} step={instance.currentStep} deletionDueAt={instance.deletionDueAt} />
        </div>
        <p className="mt-1 text-sm text-text-secondary">
          <span data-testid="project-id" className="font-mono">{instance.projectId}</span>
          {' · '}{engineLabel(instance)} · {instance.tier}
        </p>
      </div>
      <Link
        to={`/project/${instance.projectId}/sql`}
        className="inline-flex items-center gap-2 rounded-lg bg-accent-primary px-4 py-2 text-sm font-medium text-white transition-colors hover:bg-accent-primary-hover focus:outline-none focus:ring-2 focus:ring-accent-primary"
      >
        <Terminal className="h-4 w-4" /> Open SQL editor
      </Link>
    </header>
  );
}

function isRunning(instance: DatabaseInstance): boolean {
  return instance.status === 'ACTIVE' && instance.currentStage === 'COMPLETED';
}

// A database still being made, or one that failed, shows its steps at once; a running one keeps them a click away.
export function ProvisioningSection({ instance }: { readonly instance: DatabaseInstance }) {
  const [open, setOpen] = useState(false);
  const collapsible = isRunning(instance);
  const shown = !collapsible || open;
  const Chevron = open ? ChevronDown : ChevronRight;
  return (
    <section className="rounded-xl border border-border-primary bg-surface-card p-6">
      {collapsible ? (
        <button
          type="button"
          aria-expanded={open}
          onClick={() => setOpen(!open)}
          className="flex items-center gap-2 text-sm font-semibold text-text-primary"
        >
          <Chevron className="h-4 w-4" /> Provisioning steps
          <span className="font-normal text-text-secondary">(all done)</span>
        </button>
      ) : (
        <h2 className="mb-5 text-sm font-semibold text-text-primary">Provisioning Pipeline</h2>
      )}
      {shown && (
        <div className={collapsible ? 'mt-5' : ''}>
          <StageTimeline currentStage={instance.currentStage} failureReason={instance.failureReason} failureKind={instance.failureKind} />
        </div>
      )}
    </section>
  );
}
