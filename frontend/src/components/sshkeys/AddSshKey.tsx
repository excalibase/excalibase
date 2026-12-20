import { useEffect, useState } from 'react';
import { addSshKey, requestSshChallenge, useRefreshSshKeys, type SshChallenge } from '../../api/sshKeys';
import { getTwoStepStatus } from '../../api/studioMfa';
import { checkPublicKey, looksPrivate } from '../../utils/sshKeyText';
import { serverErrorMessage } from '../../utils/serverError';
import { Alert } from '../ui/v2/PageParts';
import { browserSystem } from './SystemTabs';
import { KeyStep, EXPIRY_CHOICES, type KeyDraft } from './KeyStep';
import { SignStep, type ProofDraft } from './SignStep';
import type { SshSystem } from '../../utils/sshCommands';

export type AddOutcome = { readonly kind: 'added' } | { readonly kind: 'mail' };

interface AddSshKeyProps {
  readonly byEmail: boolean;
  readonly onDone: (outcome: AddOutcome) => void;
  readonly onCancel: () => void;
}

const EMPTY_KEY: KeyDraft = { publicKey: '', name: '', expiry: EXPIRY_CHOICES[0].id };
const EMPTY_PROOF: ProofDraft = { signature: '', password: '', code: '', useRecovery: false };
const PRIVATE_WARNING = 'That is your private key. It was not sent, and it has been removed from the box. Paste the public key: the file that ends in .pub.';
// The server's one answer for a key or proof it will not take; the text to sign is spent by it.
const SPENT = 'cannot add this key';
const DAY_MS = 24 * 60 * 60 * 1000;

function expiryBody(id: string): { expiresAt?: string; noExpiry?: boolean } {
  const choice = EXPIRY_CHOICES.find((c) => c.id === id);
  if (choice?.id === 'never') return { noExpiry: true };
  return choice?.days ? { expiresAt: new Date(Date.now() + choice.days * DAY_MS).toISOString() } : {};
}

function useTwoStepOn(): boolean {
  const [on, setOn] = useState(false);
  useEffect(() => {
    let cancelled = false;
    // Unread, the code field stays hidden and the server's own refusal asks for it.
    getTwoStepStatus().then((status) => { if (!cancelled) setOn(status.enabled); }).catch(() => undefined);
    return () => { cancelled = true; };
  }, []);
  return on;
}

// Adding a key in two steps: the public key, then proof that the private half is on the person's computer.
export function AddSshKey({ byEmail, onDone, onCancel }: AddSshKeyProps) {
  const [draft, setDraft] = useState<KeyDraft>(EMPTY_KEY);
  const [proof, setProof] = useState<ProofDraft>(EMPTY_PROOF);
  const [challenge, setChallenge] = useState<SshChallenge | null>(null);
  const [system, setSystem] = useState<SshSystem>(browserSystem);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const twoStepOn = useTwoStepOn();
  const refresh = useRefreshSshKeys();

  // A private key never stays in any box.
  const guard = <T extends object>(next: T): T => {
    const entries = Object.entries(next).filter(([field]) => field !== 'password');
    const found = entries.filter(([, value]) => typeof value === 'string' && looksPrivate(value));
    setError(found.length > 0 ? PRIVATE_WARNING : null);
    return { ...next, ...Object.fromEntries(found.map(([field]) => [field, ''])) };
  };

  const askChallenge = async () => {
    const checked = checkPublicKey(draft.publicKey);
    if (!checked.ok) {
      setError(checked.reason === 'empty' ? 'Paste your public key first.' : 'That is not a public key. It is one line that starts with ssh-ed25519, ecdsa-sha2 or ssh-rsa.');
      return;
    }
    const name = draft.name.trim() || checked.comment.slice(0, 64);
    if (!name) { setError('Give the key a name, so you know it later.'); return; }
    setDraft({ ...draft, name });
    await run('Could not start', async () => {
      setChallenge(await requestSshChallenge(checked.key));
      setProof(EMPTY_PROOF);
    });
  };

  const add = async () => {
    const checked = checkPublicKey(draft.publicKey);
    if (!challenge || !checked.ok) return;
    const second = proof.useRecovery ? { recoveryCode: proof.code.trim() } : { code: proof.code.trim() };
    await run('Could not add the key', async () => {
      const waitsForMail = await addSshKey({
        publicKey: checked.key, name: draft.name.trim(), challenge: challenge.challenge, signature: proof.signature.trim(),
        ...(byEmail ? {} : { password: proof.password }), ...second, ...expiryBody(draft.expiry),
      });
      await refresh();
      onDone({ kind: waitsForMail ? 'mail' : 'added' });
    });
  };

  async function run(fallback: string, call: () => Promise<void>) {
    setBusy(true);
    setError(null);
    try {
      await call();
    } catch (err) {
      const message = serverErrorMessage(err, fallback);
      setError(message);
      if (message === SPENT) setChallenge(null);
    } finally {
      setBusy(false);
    }
  }

  return (
    <section aria-label="Add SSH key" className="flex flex-col gap-3 rounded-[10px] border border-border-primary bg-surface-card p-3.5 text-[13px]">
      <h2 className="text-base font-semibold">Add SSH key</h2>
      {error && <Alert>{error}</Alert>}
      {challenge
        ? <SignStep challenge={challenge} system={system} onSystem={setSystem} value={proof} onChange={(next) => setProof(guard(next))}
            byEmail={byEmail} twoStepOn={twoStepOn} busy={busy} onSubmit={() => { void add(); }} onBack={() => { setChallenge(null); setError(null); }} />
        : <KeyStep system={system} onSystem={setSystem} value={draft} onChange={(next) => setDraft(guard(next))}
            busy={busy} onSubmit={() => { void askChallenge(); }} onCancel={onCancel} />}
    </section>
  );
}
