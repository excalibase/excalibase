import { useId } from 'react';

const FIELD = 'mt-1 w-full rounded-lg bg-bg-secondary border border-border-primary p-2 font-mono tracking-widest text-text-primary';
const CODE_LENGTH = 6;

export const isStepUpCode = (code: string) => code.length === CODE_LENGTH && /^\d+$/.test(code);

interface StepUpFieldProps {
  readonly value: string;
  readonly onChange: (code: string) => void;
}

// Moving credit asks for the admin's current authenticator code, on top of the session. A code works once.
export function StepUpField({ value, onChange }: StepUpFieldProps) {
  const hint = useId();
  return (
    <div className="text-sm text-text-secondary">
      <label className="block">
        <span>Two-step code</span>
        <input
          className={FIELD}
          inputMode="numeric"
          autoComplete="one-time-code"
          maxLength={CODE_LENGTH}
          aria-describedby={hint}
          value={value}
          onChange={(event) => onChange(event.target.value.replaceAll(/\D/g, ''))}
        />
      </label>
      <p id={hint} className="mt-1 text-xs text-text-tertiary">The 6-digit code from your authenticator app. A code works once; wait for the next one to try again.</p>
    </div>
  );
}
