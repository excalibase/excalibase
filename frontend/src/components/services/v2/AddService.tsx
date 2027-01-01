import { Link, useSearchParams } from 'react-router-dom';
import { GuardedLink } from './GuardedLink';
import { addChoices, addSearch, isScheduledForDeletion, type AddKind } from './add/addModel';
import type { ProjectServices } from './useProjectServices';
import { BetaMark } from '../../ui/v2/BetaMark';

const addLink = (params: URLSearchParams, kind: AddKind) => ({ search: addSearch(params, kind, 1).toString() });

// Opens the Add service dialog on the first thing this caller can add; none to add hides the button.
export function AddServiceButton({ services }: { readonly services: ProjectServices }) {
  const [params] = useSearchParams();
  const first = addChoices(services)[0];
  if (!first) return null;
  return <GuardedLink to={addLink(params, first.kind)} className="pri !text-white">+ Add service</GuardedLink>;
}

// A project with nothing in it yet.
export function EmptyServices({ services }: { readonly services: ProjectServices }) {
  const [params] = useSearchParams();
  const leaving = isScheduledForDeletion(services);
  return (
    <section data-testid="services-empty" className="mx-auto max-w-2xl space-y-5 py-10 text-center">
      <h2 className="text-lg font-semibold text-text-primary">{services.canDevelop && !leaving ? 'Add your first service' : 'No services yet'}</h2>
      {!leaving && (
        <p className="text-sm text-text-secondary">
          A project holds the services that belong together: a database, apps, sites and storage. Start with whichever you need now.
        </p>
      )}
      {!services.canDevelop && !leaving && <p className="text-sm text-text-tertiary">Adding a service needs the Developer role or above on this project.</p>}
      <ul className="grid gap-3 text-left sm:grid-cols-2">
        {addChoices(services).map(({ kind, label, detail, mark }) => (
          <li key={kind}>
            <Link to={addLink(params, kind)} className="flex h-full flex-col gap-1 rounded-xl border border-border-primary bg-surface-card p-4 hover:bg-surface-hover">
              <span className="text-sm font-semibold text-text-primary">{label}{mark && <>{' '}<BetaMark stage={mark.stage} /></>}</span>
              <span className="text-xs text-text-tertiary">{detail}</span>
              {mark && <span className="text-xs text-text-secondary">{mark.note}</span>}
            </Link>
          </li>
        ))}
      </ul>
    </section>
  );
}
