import { formatWhen } from '../../../containers/appCopy';
import { headRow, td, th, tableClass, tableWrap, toneText } from '../sections';
import type { DeployAction, DeployRowView } from './deployRows';

interface Props {
  readonly rows: readonly DeployRowView[];
  readonly canAct: boolean;
  readonly onAct: (row: DeployRowView, action: DeployAction) => void;
}

// The Deploys table of the canvas: status with its note, image, who, when, and one action.
export function DeployTable({ rows, canAct, onAct }: Props) {
  return (
    <div className={tableWrap}>
      <table className={tableClass}>
        <thead>
          <tr className={headRow}>
            <th className={th}>Status</th><th className={th}>Image</th><th className={th}>Who</th><th className={th}>When</th><th className={th} />
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={row.id} data-testid={`deploy-row-${row.id}`}>
              <td className={td}>
                <span className={toneText[row.tone]}>{row.status}</span>
                {row.note && <div className="mt-0.5 text-xs text-text-tertiary">{row.note}</div>}
              </td>
              <td className={td}><code className="whitespace-nowrap text-xs">{row.image}</code></td>
              <td className={td}>{row.who}</td>
              <td className={`${td} text-text-tertiary`}>{formatWhen(row.createdAt)}</td>
              <td className={`${td} text-right`}>
                {canAct && row.action && (
                  <button type="button" className="text-accent-primary-hover hover:underline" aria-label={`${row.action.label} revision ${row.revision}`} onClick={() => onAct(row, row.action as DeployAction)}>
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
