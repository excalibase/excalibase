import type { ReactNode } from 'react';

export const FIELD_CLASS = 'inp w-full max-w-xs';

interface FieldProps {
  readonly label: string;
  readonly value: string;
  readonly onChange: (value: string) => void;
  readonly type?: string;
  readonly autoComplete?: string;
  readonly hint?: ReactNode;
}

export function Field({ label, value, onChange, type = 'text', autoComplete, hint }: FieldProps) {
  return (
    <label className="block text-[13px]">
      {label}
      <input type={type} autoComplete={autoComplete} className={`mt-1 block ${FIELD_CLASS}`} value={value} onChange={(event) => onChange(event.target.value)} />
      {hint}
    </label>
  );
}

// The authenticator code, asked for only when the account has two-step sign-in on.
export function CodeField({ value, onChange }: { readonly value: string; readonly onChange: (value: string) => void }) {
  return <Field label="Code from your authenticator app" value={value} onChange={onChange} autoComplete="one-time-code" />;
}
