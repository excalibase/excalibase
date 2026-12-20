import type { SshChallenge } from '../../api/sshKeys';
import { signCommand, type SshSystem } from '../../utils/sshCommands';
import { checkSignature } from '../../utils/sshKeyText';
import { formatInstant } from '../../utils/instant';
import { ReauthFields } from '../account/ReauthFields';
import { CommandBlock } from './CommandBlock';
import { SystemTabs } from './SystemTabs';

export interface ProofDraft {
  readonly signature: string;
  readonly password: string;
  readonly code: string;
  readonly useRecovery: boolean;
}

interface SignStepProps {
  readonly challenge: SshChallenge;
  readonly system: SshSystem;
  readonly onSystem: (next: SshSystem) => void;
  readonly value: ProofDraft;
  readonly onChange: (next: ProofDraft) => void;
  readonly byEmail: boolean;
  readonly twoStepOn: boolean;
  readonly busy: boolean;
  readonly onSubmit: () => void;
  readonly onBack: () => void;
}

function CodeField({ value, onChange }: { readonly value: ProofDraft; readonly onChange: (next: ProofDraft) => void }) {
  return (
    <div className="flex flex-wrap items-end gap-3">
      <label className="flex flex-col gap-1.5">{value.useRecovery ? 'Recovery code' : 'Code from the app'}
        <input className="inp" autoComplete="one-time-code" value={value.code} onChange={(event) => onChange({ ...value, code: event.target.value })} />
      </label>
      <button type="button" className="pb-2 text-purple-400" onClick={() => onChange({ ...value, useRecovery: !value.useRecovery, code: '' })}>
        {value.useRecovery ? 'Use the app instead' : 'Use a recovery code'}
      </button>
    </div>
  );
}

// Signing shows that the person holds the private half, without it ever leaving their computer.
export function SignStep({ challenge, system, onSystem, value, onChange, byEmail, twoStepOn, busy, onSubmit, onBack }: SignStepProps) {
  const command = signCommand(system, challenge.challenge, challenge.namespace);
  const ready = checkSignature(value.signature) && (byEmail || value.password !== '');
  return (
    <form className="flex flex-col gap-3" onSubmit={(event) => { event.preventDefault(); if (ready) onSubmit(); }}>
      <p>3. Show that the key is yours: run this where you made it. It signs a one-time text with your private key, which stays on your computer.</p>
      <SystemTabs value={system} onChange={onSystem} />
      {command && <CommandBlock command={command} label="command to sign" testId="sign-command" />}
      <p className="text-xs text-text-secondary">
        Copy everything it prints, from -----BEGIN SSH SIGNATURE----- to -----END SSH SIGNATURE-----. The text works until {formatInstant(challenge.expiresAt, 'datetime')} and for one try.
        You can add or try to add a key 5 times an hour. If your key is in another file, change the path after -f.
      </p>
      <label className="flex flex-col gap-1.5">The signature it printed
        <textarea className="inp min-h-28 w-full font-mono text-xs" spellCheck={false} autoComplete="off" value={value.signature}
          onChange={(event) => onChange({ ...value, signature: event.target.value })} />
      </label>
      {byEmail
        ? <>
            <p className="text-text-secondary">Your account has no password, so we mail you a link. The key works once you open it.</p>
            {twoStepOn && <CodeField value={value} onChange={onChange} />}
          </>
        : <ReauthFields value={value} twoStepOn={twoStepOn} onChange={(next) => onChange({ ...value, ...next })} />}
      <div className="flex gap-2">
        <button type="submit" className="pri" disabled={busy || !ready}>Add key</button>
        <button type="button" className="btn" onClick={onBack}>Back</button>
      </div>
    </form>
  );
}
