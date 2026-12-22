import { CopyButton } from './CopyRow';

interface CommandLineProps {
  readonly command: string;
  // False while the public port is off: the command is then a pattern that cannot be copied.
  readonly ready: boolean;
  readonly copyLabel: string;
}

// The command that connects from outside, under the public port's controls.
export function CommandLine({ command, ready, copyLabel }: CommandLineProps) {
  return (
    <div className="mt-2 flex flex-wrap items-center gap-2 text-xs text-text-tertiary">
      {ready ? 'Connect with' : 'Once open, connect with'}
      <code className="min-w-0 flex-1 break-all text-text-primary">{command}</code>
      <CopyButton value={command} label={copyLabel} disabledReason={ready ? undefined : 'Open the public port first'} />
    </div>
  );
}
