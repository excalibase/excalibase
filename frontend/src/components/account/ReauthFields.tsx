import type { FreshProof } from '../../api/accountDelete';

export const FIELD_CLASS = 'w-full max-w-xs px-3 py-2 bg-bg-secondary border border-border-primary rounded-lg text-text-primary focus:outline-none focus:ring-2 focus:ring-purple-500';

export interface ReauthValue {
  readonly password: string;
  readonly code: string;
  readonly useRecovery: boolean;
}

export const EMPTY_REAUTH: ReauthValue = { password: '', code: '', useRecovery: false };

// The proof the server reads: the typed code goes as a recovery code or an app code, never both.
export function toProof(value: ReauthValue): FreshProof {
  const code = value.code.trim();
  return value.useRecovery ? { password: value.password, recoveryCode: code } : { password: value.password, code };
}

interface ReauthFieldsProps {
  readonly value: ReauthValue;
  readonly onChange: (next: ReauthValue) => void;
  readonly twoStepOn: boolean;
  readonly passwordHint?: string;
}

// The password again, and the second step when it is on: what the server asks before a change that cannot be walked back.
export function ReauthFields({ value, onChange, twoStepOn, passwordHint }: ReauthFieldsProps) {
  return (
    <div className="space-y-2">
      <label className="block text-sm text-text-secondary">
        <span>Your password</span>
        <input type="password" autoComplete="current-password" className={`mt-1 block ${FIELD_CLASS}`} value={value.password}
          onChange={(event) => onChange({ ...value, password: event.target.value })} />
      </label>
      {passwordHint && <p className="text-xs text-text-tertiary">{passwordHint}</p>}
      {twoStepOn && (
        <div className="flex items-end gap-3">
          <label className="block text-sm text-text-secondary">
            <span>{value.useRecovery ? 'Recovery code' : 'Code from the app'}</span>
            <input className={`mt-1 block ${FIELD_CLASS}`} autoComplete="one-time-code" value={value.code}
              onChange={(event) => onChange({ ...value, code: event.target.value })} />
          </label>
          <button type="button" className="pb-2 text-sm text-purple-400" onClick={() => onChange({ ...value, useRecovery: !value.useRecovery, code: '' })}>
            {value.useRecovery ? 'Use the app instead' : 'Use a recovery code'}
          </button>
        </div>
      )}
    </div>
  );
}
