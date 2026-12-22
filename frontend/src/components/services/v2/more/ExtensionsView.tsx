import { useState } from 'react';
import { useCreateExtension, useDropExtension, useExtensions } from '../../../../hooks/useSchema';
import { INPUT_CLASS } from '../../../ui/inputStyles';
import type { ExtensionInfo } from '../../../../types/schema';
import type { DatabaseInstance } from '../../../../types';
import { ActionError, DropConfirm, EmptyView, ListLoading, LoadFailed, ViewHead, dangerLink, linkButton, useSingleFlight } from './MoreParts';
import { RoleGate, RoleReason } from '../../../shared/RoleGate';

function Card({ ext, children }: { readonly ext: ExtensionInfo; readonly children: React.ReactNode }) {
  const installed = ext.installedVersion !== null;
  return (
    <li data-testid={`ext-${ext.name}`} className="flex flex-col gap-1 rounded-lg border border-border-primary bg-bg-secondary p-3">
      <div className="flex items-center justify-between gap-2">
        <span className="text-sm font-medium text-text-primary">{ext.name}</span>
        {children}
      </div>
      <p className="line-clamp-2 text-xs text-text-tertiary">{ext.comment || 'No description'}</p>
      <span className={`text-xs ${installed ? 'text-ok-text' : 'text-text-tertiary'}`}>v{installed ? ext.installedVersion : ext.defaultVersion}{installed ? ' installed' : ''}</span>
    </li>
  );
}

function Group({ title, items, children }: { readonly title: string; readonly items: readonly ExtensionInfo[]; readonly children: (ext: ExtensionInfo) => React.ReactNode }) {
  if (items.length === 0) return null;
  return (
    <section className="mb-4">
      <h4 className="mb-2 text-xs font-semibold uppercase tracking-wide text-text-tertiary">{title} ({items.length})</h4>
      <ul className="grid grid-cols-1 gap-2 sm:grid-cols-2">{items.map((ext) => <Card key={ext.name} ext={ext}>{children(ext)}</Card>)}</ul>
    </section>
  );
}

export function ExtensionsView({ project }: { readonly project: DatabaseInstance }) {
  const projectId = project.projectId;
  const list = useExtensions(projectId);
  const enable = useCreateExtension(projectId);
  const disable = useDropExtension(projectId);
  const [search, setSearch] = useState('');
  const [dropping, setDropping] = useState<string | null>(null);
  const once = useSingleFlight();
  const needle = search.toLowerCase();
  const shown = (list.data ?? []).filter((e) => e.name.toLowerCase().includes(needle) || (e.comment ?? '').toLowerCase().includes(needle));

  if (list.isPending) return <ListLoading />;
  if (list.isError) return <LoadFailed what="extensions" error={list.error} onRetry={() => { void list.refetch(); }} />;

  const turnOn = (name: string) => once((done) => enable.mutate({ name }, { onSettled: done }));
  const turnOff = () => dropping && once((done) => disable.mutate({ name: dropping, cascade: true }, { onSuccess: () => setDropping(null), onSettled: done }));

  return (
    <div data-testid="extensions-page">
      <ViewHead title="Extensions" description="Postgres extensions installed in this database and the ones available."
        action={<input type="search" aria-label="Search extensions" placeholder="Search extensions" value={search} onChange={(e) => setSearch(e.target.value)} className={`${INPUT_CLASS} !w-56`} />} />
      <RoleReason projectId={projectId} need="developer" what="changing extensions" />
      <ActionError error={enable.error} fallback="The extension was not enabled" />
      <Group title="Installed" items={shown.filter((e) => e.installedVersion)}>
        {(ext) => ext.canDisable && <RoleGate projectId={projectId} need="developer" what="changing extensions" quiet><button type="button" className={dangerLink} aria-label={`Disable ${ext.name}`} onClick={() => setDropping(ext.name)}>Disable</button></RoleGate>}
      </Group>
      <Group title="Available" items={shown.filter((e) => !e.installedVersion)}>
        {(ext) => <RoleGate projectId={projectId} need="developer" what="changing extensions" quiet><button type="button" className={linkButton} aria-label={`Enable ${ext.name}`} disabled={enable.isPending} onClick={() => turnOn(ext.name)}>Enable</button></RoleGate>}
      </Group>
      {shown.length === 0 && <EmptyView title={search ? 'No extension matches' : 'No extensions'}>{search ? 'Clear the search to see them all.' : 'This database offers none.'}</EmptyView>}
      <DropConfirm open={dropping !== null} title="Disable extension" confirmLabel="Disable extension" confirmText={dropping ?? undefined}
        message={`Disabling "${dropping}" drops the objects that depend on it (cascade). Data stored in them is lost.`}
        pending={disable.isPending} error={disable.error} reset={disable.reset} onConfirm={turnOff} onClose={() => setDropping(null)} />
    </div>
  );
}
