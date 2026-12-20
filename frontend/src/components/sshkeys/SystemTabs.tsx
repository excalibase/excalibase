import type { SshSystem } from '../../utils/sshCommands';

const SYSTEMS: ReadonlyArray<{ id: SshSystem; label: string }> = [
  { id: 'linux', label: 'Linux' }, { id: 'macos', label: 'macOS' }, { id: 'windows', label: 'Windows' },
];

export function SystemTabs({ value, onChange }: { readonly value: SshSystem; readonly onChange: (next: SshSystem) => void }) {
  return (
    <div className="flex flex-wrap gap-2" role="group" aria-label="Your computer">
      {SYSTEMS.map((system) => (
        <button key={system.id} type="button" className={value === system.id ? 'pri' : 'btn'} aria-pressed={value === system.id}
          onClick={() => onChange(system.id)}>{system.label}</button>
      ))}
    </div>
  );
}

// The tab to open first: the system this browser says it runs on.
export function browserSystem(userAgent: string = globalThis.navigator?.userAgent ?? ''): SshSystem {
  if (/Windows/i.test(userAgent)) return 'windows';
  return /Mac/i.test(userAgent) ? 'macos' : 'linux';
}
