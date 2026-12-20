import { useState } from 'react';
import { Link } from 'react-router-dom';
import { useInstance } from '../../../hooks/useProvisioning';
import { TopBar } from './TopBar';
import { OrgSwitcher } from './OrgSwitcher';
import { NoticeBar } from './NoticeBar';
import { CommandPalette } from './CommandPalette';

// The server answers 404 both for a project that does not exist and for one the caller may not see, so this is one
// page for both. A project already read is left alone.
export function useProjectMissing(projectId: string): boolean {
  const { data, error } = useInstance(projectId);
  // Kept, because a failed query clears its error each time it is read again, and the page must not flicker back.
  const [missingId, setMissingId] = useState<string>();
  const refused = !data && (error as { response?: { status?: number } } | null)?.response?.status === 404;
  if (refused && missingId !== projectId) setMissingId(projectId);
  return !data && (refused || missingId === projectId);
}

export function MissingProject() {
  const [searching, setSearching] = useState(false);
  return (
    <div data-testid="studio-shell" className="flex h-screen flex-col overflow-hidden bg-bg-primary">
      <TopBar left={<OrgSwitcher />} onSearch={() => setSearching(true)} />
      <NoticeBar />
      <main className="min-w-0 flex-1 overflow-y-auto p-4 md:p-6">
        <section className="mx-auto flex max-w-xl flex-col gap-2 p-6 text-[13px]">
          <h1 className="text-lg font-semibold">Project not found</h1>
          <p className="text-text-secondary">This project was not found.</p>
          <Link className="btn self-start" to="/instances">Back to projects</Link>
        </section>
      </main>
      <CommandPalette open={searching} onOpenChange={setSearching} noProject />
    </div>
  );
}
