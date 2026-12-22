import { DELETE_NOW_WORDS } from '../../api/accountDelete';
import { FIELD_CLASS } from './ReauthFields';

// What the person types to skip the wait: the words, in any case and with any spacing between them.
export const isDeleteNowWords = (typed: string): boolean => typed.trim().split(/\s+/).join(' ').toLowerCase() === DELETE_NOW_WORDS;

interface TimingChoiceProps {
  readonly now: boolean;
  readonly onChange: (now: boolean) => void;
}

// When the account goes: after the 7 days it can be cancelled in (the default), or now, with no way back.
export function AccountTimingChoice({ now, onChange }: Readonly<TimingChoiceProps>) {
  return (
    <fieldset className="space-y-2">
      <legend className="sr-only">When to delete</legend>
      <label className="flex items-start gap-2 text-sm text-text-primary">
        <input type="radio" name="account-delete-timing" className="mt-1" data-testid="delete-timing-wait" checked={!now} onChange={() => onChange(false)} />
        <span>Wait 7 days. You can cancel until then.</span>
      </label>
      <label className="flex items-start gap-2 text-sm text-text-primary">
        <input type="radio" name="account-delete-timing" className="mt-1" data-testid="delete-timing-now" checked={now} onChange={() => onChange(true)} />
        <span>Delete now, permanently. No wait, and no way back: the account, its projects and their backups go at once.</span>
      </label>
    </fieldset>
  );
}

interface WordsFieldProps {
  readonly value: string;
  readonly onChange: (next: string) => void;
}

// The second typed confirmation of delete now.
export function DeleteNowWordsField({ value, onChange }: Readonly<WordsFieldProps>) {
  return (
    <label className="block text-sm text-text-secondary">
      <span>Type the words <span className="font-mono text-text-primary">{DELETE_NOW_WORDS}</span> to confirm</span>
      <input className={`mt-1 block ${FIELD_CLASS}`} autoComplete="off" value={value} onChange={(event) => onChange(event.target.value)} />
    </label>
  );
}
