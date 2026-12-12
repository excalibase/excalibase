import { useState } from 'react';
import { PoliciesSection } from './PoliciesSection';
import { ServiceAccountsSection } from './ServiceAccountsSection';

const SECTIONS = [
  { id: 'policies', label: 'Access policies' },
  { id: 'accounts', label: 'Service accounts' },
] as const;

// The org's Access tab: its policies and its service accounts. Shown only where the server reports iam and
// only to an Owner or Admin, since every route under it needs Admin.
export function AccessTab({ orgId }: Readonly<{ orgId: string }>) {
  const [section, setSection] = useState<(typeof SECTIONS)[number]['id']>('policies');
  return (
    <div className="space-y-4" data-testid="access-tab">
      <div className="flex gap-2">
        {SECTIONS.map(({ id, label }) => (
          <button key={id} type="button" aria-pressed={section === id} onClick={() => setSection(id)}
            className={`px-3 py-1.5 rounded text-sm ${section === id ? 'bg-purple-500/20 text-purple-400' : 'text-text-secondary hover:text-text-primary'}`}>
            {label}
          </button>
        ))}
      </div>
      {section === 'policies' ? <PoliciesSection orgId={orgId} /> : <ServiceAccountsSection orgId={orgId} />}
    </div>
  );
}
