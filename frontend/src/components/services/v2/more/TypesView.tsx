import { usePgTypes } from '../../../../hooks/useSchema';
import { Badge } from '../../../ui/v2/Badge';
import type { DatabaseInstance } from '../../../../types';
import { headRow, tableClass, tableWrap, td, th } from '../sections';
import { EmptyView, ListLoading, LoadFailed, ViewHead } from './MoreParts';

export function TypesView({ project }: { readonly project: DatabaseInstance }) {
  const types = usePgTypes(project.projectId);
  if (types.isPending) return <ListLoading />;
  if (types.isError) return <LoadFailed what="types" error={types.error} onRetry={() => { void types.refetch(); }} />;
  return (
    <div data-testid="types-page">
      <ViewHead title="Types" description="Enums and other types defined in this database." />
      {types.data.length === 0 ? <EmptyView title="No user-defined types yet">Create one in the SQL editor and it shows up here.</EmptyView> : (
        <div className={tableWrap}>
          <table className={tableClass}>
            <thead><tr className={headRow}><th className={th}>Name</th><th className={th}>Schema</th><th className={th}>Category</th><th className={th}>Values</th></tr></thead>
            <tbody>
              {types.data.map((t) => (
                <tr key={`${t.schema}.${t.name}`}>
                  <td className={`${td} font-medium text-text-primary`}>{t.name}</td>
                  <td className={`${td} text-text-secondary`}>{t.schema}</td>
                  <td className={td}><Badge>{t.type}</Badge></td>
                  <td className={td}>{t.type === 'enum' && t.values.length > 0 ? <span className="flex flex-wrap gap-1">{t.values.map((v) => <Badge key={v}>{v}</Badge>)}</span> : <span className="text-text-tertiary">-</span>}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      )}
    </div>
  );
}
