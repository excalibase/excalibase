import type { ReactNode } from 'react';
import { Box, Database, FileText, Globe, SquareTerminal } from 'lucide-react';
import { cn } from '../../../utils/cn';
import type { Start } from './startOptions';
import { BetaMark } from '../../ui/v2/BetaMark';
import { MYSQL_BETA_NOTE } from '../../../utils/engine';
import { APPS_STAGE, type StageNote } from '../../../utils/stage';

export interface StartCard {
  readonly start: Start;
  readonly label: string;
  readonly text: string;
  readonly icon: typeof Database;
  readonly disabled?: boolean;
  // Marked "Alpha" or "Beta" beside its name, with a sentence saying what that means.
  readonly mark?: StageNote;
}

const OPTION = 'relative flex flex-col gap-2 rounded-xl border bg-surface-card p-4 text-sm has-[:focus-visible]:outline has-[:focus-visible]:outline-2 has-[:focus-visible]:outline-offset-2 has-[:focus-visible]:outline-purple-300';

export function startCards(opts: { mysql: boolean; apps: boolean; sites: boolean; documentDbReason: string | null }): StartCard[] {
  return [
    { start: 'empty', label: 'Empty project', icon: Box, text: 'No services yet. Add a database, app or site when you are ready.' },
    { start: 'postgres', label: 'Postgres', icon: Database, text: 'Managed Postgres with automatic backups, and a GraphQL and REST API.' },
    ...(opts.mysql ? [{ start: 'mysql' as const, label: 'MySQL', icon: Database, text: 'MySQL 8.4 with backups, and a GraphQL and REST API. Realtime and scheduled functions are not available for MySQL yet.', mark: { stage: 'beta' as const, note: MYSQL_BETA_NOTE } }] : []),
    { start: 'documentdb', label: 'DocumentDB', icon: FileText, text: opts.documentDbReason ?? 'A document database you connect to with MongoDB drivers.', disabled: opts.documentDbReason !== null },
    ...(opts.apps ? [{ start: 'image' as const, label: 'Deploy an image', icon: SquareTerminal, text: 'Run a container image from your registry. You set the port and variables next.', mark: APPS_STAGE }] : []),
    ...(opts.sites ? [{ start: 'site' as const, label: 'Static site', icon: Globe, text: 'Host built front-end files on your own address. Deploy from CI.' }] : []),
  ];
}

interface StartWithProps {
  readonly cards: readonly StartCard[];
  readonly value: Start;
  readonly onChange: (start: Start) => void;
  // The version choice of the selected card, drawn inside it.
  readonly extra: (start: Start) => ReactNode;
}

// The "Start with" cards of New project: one radio group, the chosen card outlined.
export function StartWith({ cards, value, onChange, extra }: StartWithProps) {
  return (
    <fieldset className="m-0 flex flex-col gap-2.5 border-0 p-0">
      <legend className="pb-2.5 text-sm font-semibold text-text-primary">Start with</legend>
      <div className="grid gap-3.5" style={{ gridTemplateColumns: 'repeat(auto-fill, minmax(240px, 1fr))' }}>
        {cards.map((card) => {
          const Icon = card.icon;
          const chosen = value === card.start;
          const name = card.mark ? `${card.label} ${card.mark.stage === 'alpha' ? 'Alpha' : 'Beta'}` : card.label;
          const noteId = card.mark ? `start-${card.start}-stage` : undefined;
          return (
            <label key={card.start} className={cn(OPTION, chosen ? 'border-purple-400 bg-purple-500/10' : 'border-border-primary', card.disabled && 'cursor-not-allowed opacity-60')}>
              <input type="radio" name="start" value={card.start} checked={chosen} disabled={card.disabled} aria-label={name} aria-describedby={noteId}
                onChange={() => onChange(card.start)} className="absolute opacity-0" />
              <b className="flex items-center gap-2 text-text-primary"><Icon className={cn('h-[18px] w-[18px]', chosen ? 'text-purple-300' : 'text-text-secondary')} aria-hidden="true" />{card.label}{card.mark && <BetaMark stage={card.mark.stage} />}</b>
              <span className="text-text-tertiary">{card.text}</span>
              {card.mark && <span id={noteId} className="text-xs text-text-secondary">{card.mark.note}</span>}
              {chosen && extra(card.start)}
            </label>
          );
        })}
      </div>
    </fieldset>
  );
}
