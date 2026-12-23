import type { SuspendResult } from '../../api/adminConsole';
import { countOf } from '../../utils/plural';

// What a suspend or unsuspend did: the account's status, its apps, and any
// project whose public port or workload could not be stopped or restored
// (EXC-845). A restore that failed leaves a database down, so the admin is told
// to run it again.
const describeFailure = (item: { projectId: string; step: string; reason: string }) => `${item.projectId} (${item.step}: ${item.reason})`;

interface RetryProps {
  readonly onRetry?: () => void;
  readonly retrying?: boolean;
  readonly retryError?: string;
}

export function SuspendResultNotice({ result, onDismiss, onRetry, retrying, retryError }: { readonly result: SuspendResult; readonly onDismiss: () => void } & RetryProps) {
  const failed = result.appsFailed ?? [];
  const serving = result.servingFailed ?? [];
  const warn = failed.length > 0 || serving.length > 0;
  const verb = result.status === 'suspended' ? 'stopped' : 'restored';
  const again = result.status === 'suspended' ? 'run suspend again' : 'run unsuspend again';
  return (
    <output className={`flex justify-between rounded-lg border border-border-primary px-3 py-2 text-sm ${warn ? 'text-warn-text' : 'text-ok-text'}`}>
      <span>
        Account is now {result.status}; {countOf((result.appsStopped ?? []).length, 'app')} stopped, {(result.appsRestored ?? []).length} restored.
        {failed.map((app) => ` ${app.appName}: ${app.reason}.`)}
        {retryError && <span role="alert"> {retryError}</span>}
        {serving.length > 0 && ` Serving could not be ${verb} for: ${serving.map(describeFailure).join('; ')}; ${again}.`}
      </span>
      <span className="flex shrink-0 items-start gap-3">
        {serving.length > 0 && onRetry && (
          <button type="button" className="text-text-primary underline disabled:opacity-50" disabled={retrying} onClick={onRetry}>
            {result.status === 'suspended' ? 'Retry suspend' : 'Retry unsuspend'}
          </button>
        )}
        <button type="button" className="text-text-tertiary" onClick={onDismiss}>Dismiss</button>
      </span>
    </output>
  );
}
