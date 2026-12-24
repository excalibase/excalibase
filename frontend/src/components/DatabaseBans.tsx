import { useState } from 'react';
import { Ban, X } from 'lucide-react';
import { useAddBan, useDbBans, useLiftBan, type BanMode, type DbBans } from '../api/dbBans';
import { refusalMessage } from '../api/clusterSettings';
import { Button } from './Button';

interface DatabaseBansProps {
  readonly projectId: string;
}

const inputClass = 'w-full px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary text-sm';

const DURATIONS = [
  { hours: 1, label: '1 hour' },
  { hours: 6, label: '6 hours' },
  { hours: 24, label: '24 hours' },
  { hours: 168, label: '7 days' },
  { hours: 720, label: '30 days' },
];

const STATE_TEXT: Record<BanMode, string> = {
  enforced: "A blocked address is refused at this database's public port. Every other address is admitted.",
  stored:
    "Saved, not applied: this database's allow-list admits only its listed addresses, so the blocks wait behind it. " +
    'They apply if the allow-list is changed to any address.',
  'host-only':
    'This host publishes its database on its own interface, so there is no public port to block at. Use the' +
    " host's firewall.",
};

const NOTHING_TO_HOLD =
  "This database's allow-list admits only its listed addresses, so there is nothing else to block. " +
  'A block saved here applies only if the allow-list is changed to any address.';

const stateText = ({ mode, bans }: DbBans) => (mode === 'stored' && bans.length === 0 ? NOTHING_TO_HOLD : STATE_TEXT[mode]);

// DatabaseBans shows and edits the addresses refused at the public port (EXC-923).
// The server validates every entry; Studio only collects them.
export function DatabaseBans({ projectId }: DatabaseBansProps) {
  const query = useDbBans(projectId, true);
  const add = useAddBan(projectId);
  const lift = useLiftBan(projectId);
  const current = query.data;

  if (query.isError) {
    return (
      <p className="text-xs text-text-tertiary mt-3" data-testid="bans">
        Blocked addresses could not be read: {refusalMessage(query.error)}
      </p>
    );
  }
  if (!current) return null;
  const editable = current.canChange && !current.singleHost;

  return (
    <div className="mt-4 border-t border-border-primary pt-3" data-testid="bans">
      <h5 className="flex items-center gap-2 text-sm font-medium text-text-primary mb-1">
        <Ban className="w-4 h-4" /> Blocked addresses
      </h5>
      <p className="text-xs text-text-secondary mb-2" data-testid="bans-state">
        {stateText(current)}
      </p>
      {current.bans.length > 0 && <BanList current={current} editable={editable} onLift={(cidr) => lift.mutate(cidr)} lifting={lift.isPending} />}
      {editable && <BanForm max={current.max} saving={add.isPending} onBlock={(ban, onSaved) => add.mutate(ban, { onSuccess: onSaved })} />}
      {(add.isError || lift.isError) && (
        <p role="alert" className="text-xs text-color-error mt-2">
          {refusalMessage(add.error ?? lift.error)}
        </p>
      )}
    </div>
  );
}

interface BanListProps {
  readonly current: DbBans;
  readonly editable: boolean;
  readonly lifting: boolean;
  readonly onLift: (cidr: string) => void;
}

function BanList({ current, editable, lifting, onLift }: BanListProps) {
  return (
    <ul className="space-y-1 mb-2" data-testid="bans-list">
      {current.bans.map((ban) => (
        <li key={ban.cidr} className="flex flex-wrap items-center gap-2 rounded-md border border-border-primary px-2 py-1 text-xs">
          <span className="font-mono">{ban.cidr}</span>
          <span className="text-text-tertiary">lifts {new Date(ban.expiresAt).toLocaleString()}</span>
          {ban.note && <span className="text-text-secondary">{ban.note}</span>}
          {editable && (
            <button
              type="button"
              aria-label={`Lift ${ban.cidr}`}
              disabled={lifting}
              className="ml-auto text-text-tertiary hover:text-text-primary"
              onClick={() => onLift(ban.cidr)}
            >
              <X className="w-3 h-3" />
            </button>
          )}
        </li>
      ))}
    </ul>
  );
}

interface BanFormProps {
  readonly max: number;
  readonly saving: boolean;
  readonly onBlock: (ban: { cidr: string; hours: number; note: string }, onSaved: () => void) => void;
}

function BanForm({ max, saving, onBlock }: BanFormProps) {
  const [cidr, setCidr] = useState('');
  const [hours, setHours] = useState(24);
  const [note, setNote] = useState('');

  const submit = () => {
    const address = cidr.trim();
    if (address === '') return;
    onBlock({ cidr: address, hours, note: note.trim() }, () => {
      setCidr('');
      setNote('');
    });
  };

  return (
    <div className="space-y-2">
      <div className="flex flex-wrap gap-2">
        <label htmlFor="ban-address" className="sr-only">
          Address to block
        </label>
        <input
          id="ban-address"
          className={`${inputClass} flex-1 min-w-40`}
          value={cidr}
          placeholder="203.0.113.7 or 198.51.100.0/24"
          onChange={(e) => setCidr(e.target.value)}
        />
        <label htmlFor="ban-hours" className="sr-only">
          Block for
        </label>
        <select id="ban-hours" className={`${inputClass} w-auto`} value={hours} onChange={(e) => setHours(Number(e.target.value))}>
          {DURATIONS.map((duration) => (
            <option key={duration.hours} value={duration.hours}>
              {duration.label}
            </option>
          ))}
        </select>
      </div>
      <div className="flex gap-2">
        <label htmlFor="ban-note" className="sr-only">
          Note
        </label>
        <input id="ban-note" className={inputClass} value={note} maxLength={200} placeholder="Note (optional)" onChange={(e) => setNote(e.target.value)} />
        <Button size="sm" type="button" disabled={saving} onClick={submit} data-testid="bans-add">
          Block
        </Button>
      </div>
      <p className="text-xs text-text-tertiary">
        Up to {max} addresses, each a host or a range of at least IPv4 /16 or IPv6 /32, blocked from 1 hour to 30 days. Blocking a
        shared address (office NAT, VPN, mobile carrier) blocks everyone behind it.
      </p>
    </div>
  );
}
