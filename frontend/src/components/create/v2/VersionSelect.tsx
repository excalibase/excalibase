import { Loader2 } from 'lucide-react';

export interface VersionOption {
  readonly value: string;
  readonly label?: string;
  // A version that is listed but cannot be chosen yet.
  readonly disabled?: boolean;
}

interface VersionSelectProps {
  readonly label: string;
  // The word shown beside the list.
  readonly text?: string;
  readonly versions: readonly VersionOption[];
  readonly value: string;
  readonly onChange: (version: string) => void;
  readonly isLoading: boolean;
  readonly error: unknown;
  // Say "Choose a version" first: the major a database lives on is the person's to pick.
  readonly placeholder?: string;
  readonly testId: string;
}

// The version of the chosen engine; only versions the platform supports are listed.
export function VersionSelect({ label, text = 'Version', versions, value, onChange, isLoading, error, placeholder, testId }: VersionSelectProps) {
  if (isLoading) return <span className="flex items-center gap-2 text-xs text-text-tertiary"><Loader2 className="h-3.5 w-3.5 animate-spin" aria-hidden="true" /> Loading supported versions...</span>;
  if (error != null) return <span data-testid={testId} className="text-xs text-red-400">Supported versions could not be loaded, so none can be offered. Retry in a moment.</span>;
  return (
    <span className="flex flex-wrap items-center gap-2 text-xs text-text-secondary">
      {text}
      <select aria-label={label} value={value} onChange={(event) => onChange(event.target.value)} className="inp px-2 py-1">
        {placeholder && <option value="">{placeholder}</option>}
        {versions.map((version) => <option key={version.value} value={version.value} disabled={version.disabled}>{version.label ?? version.value}</option>)}
      </select>
      <span className="text-text-tertiary">only supported versions are listed</span>
    </span>
  );
}
