import { makeKeyCommands, type SshSystem } from '../../utils/sshCommands';
import { CommandBlock } from './CommandBlock';
import { SystemTabs } from './SystemTabs';

export const EXPIRY_CHOICES: ReadonlyArray<{ id: string; label: string; days?: number }> = [
  { id: 'year', label: 'After 1 year' },
  { id: '30', label: 'After 30 days', days: 30 },
  { id: '90', label: 'After 90 days', days: 90 },
  { id: 'never', label: 'Never' },
];

export interface KeyDraft {
  readonly publicKey: string;
  readonly name: string;
  readonly expiry: string;
}

interface KeyStepProps {
  readonly system: SshSystem;
  readonly onSystem: (next: SshSystem) => void;
  readonly value: KeyDraft;
  readonly onChange: (next: KeyDraft) => void;
  readonly busy: boolean;
  readonly onSubmit: () => void;
  readonly onCancel: () => void;
}

export function KeyStep({ system, onSystem, value, onChange, busy, onSubmit, onCancel }: KeyStepProps) {
  const commands = makeKeyCommands(system);
  return (
    <form className="flex flex-col gap-3" onSubmit={(event) => { event.preventDefault(); onSubmit(); }}>
      <p className="text-text-secondary">
        A key has two halves. The <b>public</b> half goes here. The <b>private</b> half stays on your computer: never paste or send it to anyone, us included.
      </p>
      <SystemTabs value={system} onChange={onSystem} />
      <p>1. Make a key{system === 'windows' ? ' (in PowerShell)' : ''}. Skip this if you already made one for Excalibase.</p>
      <CommandBlock command={commands.make} label="command to make a key" />
      <p>2. Print the public half, and paste that line below.</p>
      <CommandBlock command={commands.show} label="command to print the public key" />
      <label className="flex flex-col gap-1.5">Your public key
        <textarea className="inp min-h-20 w-full font-mono text-xs" placeholder="ssh-ed25519 AAAA…" spellCheck={false} autoComplete="off"
          value={value.publicKey} onChange={(event) => onChange({ ...value, publicKey: event.target.value })} />
      </label>
      <div className="flex flex-wrap gap-3">
        <label className="flex flex-1 basis-52 flex-col gap-1.5">Name for this key
          <input className="inp" maxLength={64} value={value.name} onChange={(event) => onChange({ ...value, name: event.target.value })} />
        </label>
        <label className="flex flex-1 basis-40 flex-col gap-1.5">Stops working
          <select className="inp" value={value.expiry} onChange={(event) => onChange({ ...value, expiry: event.target.value })}>
            {EXPIRY_CHOICES.map((choice) => <option key={choice.id} value={choice.id}>{choice.label}</option>)}
          </select>
        </label>
      </div>
      <div className="flex gap-2">
        <button type="submit" className="pri" disabled={busy}>Continue</button>
        <button type="button" className="btn" onClick={onCancel}>Cancel</button>
      </div>
    </form>
  );
}
