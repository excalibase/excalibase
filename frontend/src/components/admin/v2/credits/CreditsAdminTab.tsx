import { useState } from 'react';
import { cn } from '../../../../utils/cn';
import { BulkGrantPanel } from './BulkGrantPanel';
import { CampaignHistory } from './CampaignHistory';
import { SingleGrantPanel } from './SingleGrantPanel';

const SECTIONS = [
  { id: 'one', label: 'Grant to one org' },
  { id: 'many', label: 'Grant to many' },
  { id: 'history', label: 'Campaigns' },
] as const;

type SectionId = (typeof SECTIONS)[number]['id'];

// The admin's Credits page: give credit to one organization, to many at once, and see what each campaign reached.
export function CreditsAdminTab() {
  const [section, setSection] = useState<SectionId>('one');
  return (
    <div className="space-y-4">
      <fieldset className="m-0 inline-flex min-w-0 rounded-lg border border-border-primary p-0.5">
        <legend className="sr-only">Credit actions</legend>
        {SECTIONS.map((item) => (
          <button key={item.id} type="button" aria-pressed={section === item.id} onClick={() => setSection(item.id)}
            className={cn('rounded-md px-3 py-1.5 text-sm', section === item.id ? 'bg-warn-surface text-text-primary' : 'text-text-secondary hover:text-text-primary')}>
            {item.label}
          </button>
        ))}
      </fieldset>
      {section === 'one' && <SingleGrantPanel />}
      {section === 'many' && <BulkGrantPanel />}
      {section === 'history' && <CampaignHistory />}
    </div>
  );
}
