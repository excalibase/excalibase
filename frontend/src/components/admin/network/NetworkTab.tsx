import { Fragment, useState } from 'react';
import { ChevronDown, ChevronRight } from 'lucide-react';
import type { AttackReport, AttackSource, AttackWindow, AttackedDatabase } from '../../../api/adminNetwork';
import { useNetworkAttacks } from '../../../hooks/useAdminNetwork';
import { cn } from '../../../utils/cn';
import { serverErrorMessage } from '../../../utils/serverError';
import { Lede, Notice, Panel, Pill } from '../analytics/AnalyticsKit';
import { IsolationPanel, RowIsolation, isolationUsable, useIsolationState, type IsolationState } from './IsolationControls';
import { countOf } from '../../../utils/plural';

const WINDOWS: { id: AttackWindow; label: string }[] = [{ id: '1h', label: 'Last hour' }, { id: '24h', label: 'Last 24 hours' }];
const SOURCE_HEADERS = ['Address', 'Dropped flows', 'SYNs', 'Failed logins'];
const NO_DATA_SOURCE = 503;

function WindowPicker({ value, onChange }: { readonly value: AttackWindow; readonly onChange: (next: AttackWindow) => void }) {
  return (
    <fieldset className="flex gap-1 border-0 p-0 m-0">
      <legend className="sr-only">Window</legend>
      {WINDOWS.map((option) => (
        <button
          key={option.id} type="button" aria-pressed={value === option.id} onClick={() => onChange(option.id)}
          className={cn('px-3 py-1 text-sm rounded-md border border-border-primary', value === option.id ? 'bg-bg-secondary text-text-primary' : 'text-text-secondary')}
        >
          {option.label}
        </button>
      ))}
    </fieldset>
  );
}

function SourcesTable({ database }: { readonly database: AttackedDatabase }) {
  return (
    <table className="w-full text-sm" aria-label={`Sources hitting ${database.name}`}>
      <thead>
        <tr className="text-left text-xs text-text-tertiary">
          {SOURCE_HEADERS.map((header) => <th key={header} className="py-1 font-medium">{header}</th>)}
        </tr>
      </thead>
      <tbody>
        {database.sources.map((source) => (
          <tr key={source.address} className="border-t border-border-primary">
            <td className="py-1 font-mono text-xs">{source.address}</td>
            <td className="py-1 tabular-nums">{source.droppedFlows}</td>
            <td className="py-1 tabular-nums">{source.synFlows}</td>
            <td className="py-1 tabular-nums">{source.failedLogins}</td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

const hits = (source: AttackSource) => source.droppedFlows + source.synFlows + source.failedLogins;

function DatabaseRow({ database, isolation }: { readonly database: AttackedDatabase; readonly isolation: IsolationState }) {
  const [open, setOpen] = useState(false);
  const worst = database.sources[0];
  const Chevron = open ? ChevronDown : ChevronRight;
  return (
    <Fragment>
      <tr className="border-b border-border-primary align-top">
        <td className="py-2">
          <button type="button" aria-expanded={open} aria-label={`${database.name}, ${countOf(database.sources.length, 'source')}`} onClick={() => setOpen(!open)} className="flex items-center gap-1 text-left">
            <Chevron className="w-4 h-4 text-text-tertiary" aria-hidden="true" />
            <span className="text-text-primary">{database.name}</span>
          </button>
          <div className="pl-5 font-mono text-xs text-text-tertiary">{database.projectId}</div>
        </td>
        <td className="py-2">{database.org.name}</td>
        <td className="py-2 font-mono text-xs">{worst.address}</td>
        <td className="py-2 tabular-nums">{hits(worst)}</td>
        <td className="py-2 tabular-nums">{database.sources.length}</td>
        {isolationUsable(isolation) && <td className="py-2"><RowIsolation state={isolation} projectId={database.projectId} label={database.name} /></td>}
      </tr>
      {open && <tr><td colSpan={6} className="pb-3 pl-5"><SourcesTable database={database} /></td></tr>}
    </Fragment>
  );
}

const DATABASE_HEADERS = ['Database', 'Organization', 'Top source', 'Its hits', 'Sources'];

function Databases({ databases, isolation }: { readonly databases: readonly AttackedDatabase[]; readonly isolation: IsolationState }) {
  const headers = isolationUsable(isolation) ? [...DATABASE_HEADERS, 'Isolation'] : DATABASE_HEADERS;
  return (
    <div className="overflow-x-auto">
      <table className="w-full text-sm" aria-label="Attacked databases">
        <thead>
          <tr className="text-left text-xs text-text-tertiary border-b border-border-primary">
            {headers.map((header) => <th key={header} className="py-2 font-medium">{header}</th>)}
          </tr>
        </thead>
        <tbody>{databases.map((database) => <DatabaseRow key={database.projectId} database={database} isolation={isolation} />)}</tbody>
      </table>
    </div>
  );
}

function SharedSources({ report }: { readonly report: AttackReport }) {
  if (report.sharedSources.length === 0) return null;
  return (
    <Panel title="Shared sources" hint="One address on three or more databases: a candidate for a platform-wide block.">
      <ul className="space-y-1 text-sm">
        {report.sharedSources.map((shared) => (
          <li key={shared.address} className="flex items-center gap-2">
            <span className="font-mono text-xs">{shared.address}</span>
            <Pill tone="warn">{shared.databases} databases</Pill>
          </li>
        ))}
      </ul>
    </Panel>
  );
}

function Body({ report, isolation }: { readonly report: AttackReport; readonly isolation: IsolationState }) {
  if (report.mode === 'host-only') {
    return (
      <div className="space-y-4">
        <Notice title="Nothing to show on a single host">{report.reason}</Notice>
        <IsolationPanel state={isolation} />
      </div>
    );
  }
  return (
    <div className="space-y-4">
      {!report.sources.hubbleFlows && (
        <Notice title="Hubble is not shipping flows">There were no flow lines in the last 24 hours, so dropped flows and SYNs are unknown. Failed logins below are still read from the database logs.</Notice>
      )}
      {report.unattributedSeries > 0 && (
        <Notice title={`${report.unattributedSeries} series not tied to one database`}>
          A flow or login line that names no database, or more than one, is left out of the table rather than guessed.
        </Notice>
      )}
      <IsolationPanel state={isolation} />
      <SharedSources report={report} />
      {report.databases.length === 0
        ? <p className="text-sm text-text-tertiary">No attacks seen in this window.</p>
        : (
          <Panel title="Databases by attack traffic" hint="Dropped flows and SYNs have no handshake, so their addresses may be spoofed; failed logins are proof of a real client.">
            <Databases databases={report.databases} isolation={isolation} />
          </Panel>
        )}
    </div>
  );
}

function Result({ query, isolation }: { readonly query: ReturnType<typeof useNetworkAttacks>; readonly isolation: IsolationState }) {
  if (query.isLoading) return <p className="text-sm text-text-tertiary">Reading flows and logs...</p>;
  if (query.error || !query.data) {
    const status = (query.error as { response?: { status?: number } } | null)?.response?.status;
    const reason = serverErrorMessage(query.error, 'The attack view could not be read');
    if (status === NO_DATA_SOURCE) return <Notice title="No data source" tone="bad">{reason}</Notice>;
    return <p role="alert" className="text-sm text-bad-text">{reason}</p>;
  }
  return <Body report={query.data} isolation={isolation} />;
}

// Who hit which database, from Hubble flows and failed logins in Loki (EXC-924).
// It only reads: banning an address belongs to the ban API, not to this tab.
export function NetworkTab() {
  const [span, setSpan] = useState<AttackWindow>('1h');
  const query = useNetworkAttacks(span);
  const isolation = useIsolationState();
  return (
    <div className="space-y-4">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <Lede title="Network">Dropped flows, SYNs and failed logins per database, by source address.</Lede>
        <WindowPicker value={span} onChange={setSpan} />
      </div>
      <Result query={query} isolation={isolation} />
    </div>
  );
}
