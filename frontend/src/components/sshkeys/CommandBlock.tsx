import { CopyButton } from '../services/v2/connect/CopyRow';

// A command to run on the person's own computer, wrapped so it fits a phone, with its Copy button.
export function CommandBlock({ command, label, testId }: { readonly command: string; readonly label: string; readonly testId?: string }) {
  return (
    <div className="flex items-start gap-2">
      <code data-testid={testId} className="min-w-0 flex-1 whitespace-pre-wrap break-all rounded-md border border-border-secondary bg-bg-input px-2 py-1.5 text-xs">{command}</code>
      <CopyButton value={command} label={`Copy ${label}`} />
    </div>
  );
}
