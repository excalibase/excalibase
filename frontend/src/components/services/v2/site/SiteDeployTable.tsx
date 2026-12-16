import { formatWhen } from '../../../containers/appCopy';
import { headRow, td, th, tableClass, tableWrap, toneText } from '../sections';
import type { SiteDeployRow } from './siteDeployRows';

interface Props {
  readonly rows: readonly SiteDeployRow[];
  readonly canRollBack: boolean;
  readonly onRollBack: (row: SiteDeployRow) => void;
}

// The Deploys table of the Site board: status with its note, files, who, when, and Roll back.
export function SiteDeployTable({ rows, canRollBack, onRollBack }: Props) {
  return (
    <div className={tableWrap}>
      <table className={tableClass} aria-label="Deploys">
        <thead>
          <tr className={headRow}><th className={th}>Status</th><th className={th}>Files</th><th className={th}>Who</th><th className={th}>When</th><th className={th} /></tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={row.id} data-testid={`site-deploy-row-${row.id}`}>
              <td className={td}>
                <span className={toneText[row.tone]} data-testid={`site-deploy-status-${row.id}`}>{row.status}</span>
                {row.note && <div className="mt-0.5 text-xs text-text-tertiary">{row.note}</div>}
              </td>
              <td className={td}>{row.files}</td>
              <td className={td}>{row.who}</td>
              <td className={`${td} text-text-tertiary`}>{formatWhen(row.createdAt)}{row.label && <code className="ml-2 text-xs">{row.label}</code>}</td>
              <td className={`${td} text-right`}>
                {canRollBack && row.action && (
                  <button type="button" className="text-accent-primary-hover hover:underline" aria-label={`Roll back to the deploy of ${formatWhen(row.createdAt)}`} data-testid={`site-rollback-${row.id}`} onClick={() => onRollBack(row)}>
                    {row.action.label}
                  </button>
                )}
              </td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}
