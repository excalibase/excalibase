import { useEffect, useState } from 'react';
import { Check, Copy, Eye, EyeOff, Trash2 } from 'lucide-react';
import { useParams } from 'react-router-dom';
import { ConfirmModal } from '../../ui/ConfirmModal';
import { ErrorState } from '../../ui/v2/ErrorState';
import { Alert } from '../../ui/v2/PageParts';
import { card } from '../../services/v2/sections';
import { useDeleteVaultSecret, useProjectSecretNames, useVaultSecret, useVaultStatus } from '../../../hooks/useVault';
import { useAuthStore } from '../../../stores/auth-store';
import { serverErrorMessage } from '../../../utils/serverError';
import { toast } from '../../../utils/toast';
import { EmptyNote, LoadingRows, ProjectPage } from './ProjectPage';

const PKI_PREFIX = 'pki/';
const REVEAL_MS = 30_000;
const rowId = (path: string) => path.replaceAll('/', '-');

// The secrets stored under this project's path in the vault. Only platform staff can reveal or delete one;
// a revealed value hides itself after 30 seconds.
export function VaultV2() {
  const { projectId } = useParams<{ projectId: string }>();
  const { data: status } = useVaultStatus();
  const list = useProjectSecretNames(projectId ?? '');
  const platformStaff = useAuthStore((s) => s.user?.role === 'platform_admin' || s.user?.role === 'platform_operator');
  const [search, setSearch] = useState('');
  const [revealed, setRevealed] = useState<string | null>(null);
  const [deleting, setDeleting] = useState<string | null>(null);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const remove = useDeleteVaultSecret();

  useEffect(() => {
    if (!revealed) return undefined;
    const timer = setTimeout(() => setRevealed(null), REVEAL_MS);
    return () => clearTimeout(timer);
  }, [revealed]);

  const paths = (list.data ?? [])
    .filter((p) => !p.startsWith(PKI_PREFIX))
    .filter((p) => search === '' || p.toLowerCase().includes(search.toLowerCase()));

  if (status?.sealed) {
    return (
      <ProjectPage testId="vault-page" title="Secrets">
        <EmptyNote>
          <span className="block font-semibold text-text-primary">Secrets cannot be read right now</span>
          {platformStaff ? 'Unseal the vault to view them.' : 'Try again in a few minutes.'}
        </EmptyNote>
      </ProjectPage>
    );
  }

  const confirmDelete = () => {
    if (!deleting) return;
    setDeleteError(null);
    remove.mutate(deleting, {
      onSuccess: () => { setDeleting(null); setRevealed(null); },
      // The dialog closes so the reason is not hidden behind it.
      onError: (err) => { setDeleting(null); setDeleteError(serverErrorMessage(err, 'The secret was not deleted')); },
    });
  };

  return (
    <ProjectPage testId="vault-page" title="Secrets" description={list.isSuccess ? `${paths.length} secret${paths.length === 1 ? '' : 's'}` : 'The credentials stored for this project.'}>
      {deleteError && <Alert testId="vault-delete-error">{deleteError}</Alert>}
      <input type="search" aria-label="Filter secrets" placeholder="Filter secrets..." className="inp w-full" value={search}
        onChange={(e) => setSearch(e.target.value)} data-testid="vault-search" />
      {!platformStaff && (
        <p className="text-[13px] text-text-secondary" data-testid="vault-names-only">
          Only names are listed. Stored values are not shown here. If you lost a database password, reset it from the Connect tab of the database.
        </p>
      )}
      {list.isLoading && <LoadingRows label="Loading secrets" />}
      {list.isError && (
        <ErrorState title="The secrets could not be read" onRetry={() => { void list.refetch(); }}>{serverErrorMessage(list.error, 'Nothing was changed; try again in a moment.')}</ErrorState>
      )}
      {list.isSuccess && paths.length === 0 && <EmptyNote>No secrets found.</EmptyNote>}
      <ul className="space-y-2" data-testid="vault-secrets-list">
        {paths.map((path) => (
          <SecretRow key={path} path={path} name={platformStaff ? path : path.replace(`projects/${projectId}/`, '')} open={revealed === path} actions={platformStaff}
            onToggle={() => setRevealed(revealed === path ? null : path)} onDelete={() => setDeleting(path)} />
        ))}
      </ul>
      <ConfirmModal open={deleting !== null} onClose={() => setDeleting(null)} onConfirm={confirmDelete} destructive
        title="Delete secret" message={`Permanently delete "${deleting}"? This cannot be undone.`}
        confirmText={deleting?.split('/').pop() ?? ''} confirmLabel="Delete secret" loading={remove.isPending} />
    </ProjectPage>
  );
}

interface RowProps {
  readonly path: string;
  // What the row is called on screen.
  readonly name: string;
  readonly open: boolean;
  // Whether this caller may reveal and delete.
  readonly actions: boolean;
  readonly onToggle: () => void;
  readonly onDelete: () => void;
}

function SecretRow({ path, name, open, actions, onToggle, onDelete }: RowProps) {
  const id = rowId(path);
  const secret = useVaultSecret(open ? path : null);
  const [copied, setCopied] = useState<string | null>(null);
  const copy = (value: string, key: string) => {
    navigator.clipboard.writeText(value).then(
      () => { setCopied(key); setTimeout(() => setCopied(null), 2000); },
      () => toast.error('Could not copy to the clipboard'),
    );
  };
  return (
    <li className={card} data-testid={`vault-secret-row-${id}`}>
      <div className="flex items-center justify-between gap-3">
        <code className="min-w-0 truncate text-[13px] text-text-primary">{name}</code>
        {actions && (
          <div className="flex gap-1">
            <button type="button" className="ghost" aria-label={`${open ? 'Hide' : 'Reveal'} ${path}`} aria-pressed={open} onClick={onToggle} data-testid={`vault-reveal-${id}`}>
              {open ? <EyeOff className="h-4 w-4" aria-hidden="true" /> : <Eye className="h-4 w-4" aria-hidden="true" />}
            </button>
            <button type="button" className="ghost" aria-label={`Delete ${path}`} onClick={onDelete} data-testid={`vault-delete-${id}`}>
              <Trash2 className="h-4 w-4" aria-hidden="true" />
            </button>
          </div>
        )}
      </div>
      {open && secret.isLoading && <LoadingRows label="Loading the secret" />}
      {open && secret.isError && <Alert>{serverErrorMessage(secret.error, 'The secret could not be read')}</Alert>}
      {open && secret.data && (
        <dl className="space-y-1.5 border-t border-border-primary pt-3" data-testid="vault-secret-values">
          {Object.entries(secret.data).map(([key, value]) => (
            <div key={key} className="flex items-center gap-3">
              <dt className="w-24 shrink-0 text-xs text-text-tertiary">{key}</dt>
              <dd className="min-w-0 flex-1 truncate font-mono text-[13px]">{key === 'password' ? '••••••••' : value}</dd>
              <button type="button" className="ghost" aria-label="Copy" title={`Copy ${key}`} onClick={() => copy(value, key)}>
                {copied === key ? <Check className="h-3.5 w-3.5 text-ok-text" aria-hidden="true" /> : <Copy className="h-3.5 w-3.5" aria-hidden="true" />}
              </button>
            </div>
          ))}
        </dl>
      )}
    </li>
  );
}
