import { useCallback, useEffect, useRef, useState } from 'react';
import { apiErrorMessage } from '../../api/apps';
import {
  useAppPreviewSettings,
  useRemoveAppPreview,
  useSetAppPreviewAccess,
  useSetAppPreviewMode,
  type AppPreview,
  type AppPreviewAccess,
  type AppPreviewMode,
  type AppPreviewStatus,
} from '../../api/appPreviews';
import { useFeatureEnabled } from '../../hooks/useDeploymentMode';
import { Spinner, secondaryButton } from './ContainerBits';

interface Props {
  readonly projectId: string;
  readonly appId: string;
  readonly canDevelop: boolean;
  readonly canAdmin: boolean;
}

const STATUS: Record<AppPreviewStatus, { label: string; tone: string }> = {
  BUILDING: { label: 'Building', tone: 'text-amber-400' },
  READY: { label: 'Ready', tone: 'text-emerald-400' },
  FAILED: { label: 'Failed', tone: 'text-red-400' },
  REMOVING: { label: 'Removing', tone: 'text-text-tertiary' },
};

// Each opt-in reaches past the preview itself, so each says what it opens.
const ACCESS: { key: keyof AppPreviewAccess; label: string; warning: string }[] = [
  {
    key: 'secrets',
    label: 'Give previews the build-visible secrets',
    warning: 'Every pull request in this repository builds with them, and the code can read them.',
  },
  {
    key: 'apiAccess',
    label: 'Let previews call this project’s API',
    warning: 'Adds each preview’s address to the project’s CORS list, so unreviewed code can reach the production API.',
  },
  {
    key: 'publicLinks',
    label: 'Post preview links on public repositories',
    warning: 'Anyone who can read the repository can open the previews.',
  },
];

const isMode = (value: string): value is AppPreviewMode => value === 'off' || value === 'pull-requests';

// What the row says about the sweep: nothing without an expiry (a removal has begun), the local day while it is
// ahead, and "due for removal" once it has passed.
function expiryNote(expiresAt: string | undefined): string {
  if (!expiresAt) return '';
  const date = new Date(expiresAt);
  if (Number.isNaN(date.getTime())) return '';
  if (date.getTime() <= Date.now()) return ' · due for removal';
  return ` · removed on ${date.toLocaleDateString()} unless pushed to`;
}

// Previews of pull requests (EXC-660): hidden until the server turns apppreviews on. The card shows the
// previews and their links, never a variable's value; the variables have their own editor below it.
export function AppPreviews(props: Props) {
  const { enabled } = useFeatureEnabled('apppreviews');
  return enabled ? <Card {...props} /> : null;
}

function Card({ projectId, appId, canDevelop, canAdmin }: Props) {
  const { data, error } = useAppPreviewSettings(projectId, appId, true);
  const remove = useRemoveAppPreview(projectId, appId);
  const [confirming, setConfirming] = useState<string | null>(null);
  // Where focus goes once a confirmed removal is over: back to the row's Remove after a failure, to the heading
  // after a success, because the row's own button may be gone or no longer offered.
  const [restoreFor, setRestoreFor] = useState<string | null>(null);
  const [headingFocus, setHeadingFocus] = useState(0);
  const heading = useRef<HTMLHeadingElement>(null);
  const restored = useCallback(() => setRestoreFor(null), []);
  useEffect(() => {
    if (headingFocus > 0) heading.current?.focus();
  }, [headingFocus]);
  const previews = data?.previews ?? [];
  return (
    <section className="space-y-2" data-testid="app-previews">
      <h4 ref={heading} tabIndex={-1} className="text-sm font-semibold text-text-primary">
        Previews
      </h4>
      {error && (
        <p role="alert" className="text-sm text-text-secondary" data-testid="app-previews-error">
          {apiErrorMessage(error, 'Previews could not be loaded')}
        </p>
      )}
      {!error && !data && <Spinner />}
      {data && (
        <>
          <p className="text-xs text-text-tertiary">
            A preview runs a pull request&apos;s code at its own hard-to-guess link, kept out of search engines. It gets none
            of this app&apos;s variables unless listed under Preview variables, and never the production database. A pull
            request from a fork never gets one.
          </p>
          <ModeSelect projectId={projectId} appId={appId} mode={data.mode} canDevelop={canDevelop} />
          {canAdmin && <AccessSwitches projectId={projectId} appId={appId} access={data} />}
          <p className="text-xs text-text-secondary" data-testid="app-previews-usage">
            {data.used ?? 0} of {data.max ?? 0} previews in use across the project
          </p>
          {previews.length === 0 && (
            <p className="text-sm text-text-tertiary" data-testid="app-previews-empty">
              No previews yet. Open a pull request on the connected repository to get one.
            </p>
          )}
          <ul className="divide-y divide-border-primary">
            {previews.map((preview) => (
              <PreviewRow
                key={preview.id}
                preview={preview}
                showAPIAccess={data.apiAccess === true}
                canDevelop={canDevelop}
                confirming={confirming === preview.id}
                busy={remove.isPending}
                onAsk={() => {
                  remove.reset();
                  setConfirming(preview.id);
                }}
                restoreFocus={restoreFor === preview.id}
                onRestored={restored}
                onCancel={() => setConfirming(null)}
                onConfirm={() =>
                  remove.mutate(preview.id, {
                    onSuccess: () => setHeadingFocus((count) => count + 1),
                    onError: () => setRestoreFor(preview.id),
                    onSettled: () => setConfirming(null),
                  })
                }
              />
            ))}
          </ul>
          {remove.error && (
            <p role="alert" className="text-xs text-red-400" data-testid="app-preview-remove-error">
              {apiErrorMessage(remove.error, 'The preview could not be removed')}
            </p>
          )}
        </>
      )}
    </section>
  );
}

interface RowProps {
  readonly preview: AppPreview;
  readonly showAPIAccess: boolean;
  readonly canDevelop: boolean;
  readonly confirming: boolean;
  readonly busy: boolean;
  readonly restoreFocus: boolean;
  readonly onRestored: () => void;
  readonly onAsk: () => void;
  readonly onCancel: () => void;
  readonly onConfirm: () => void;
}

function PreviewRow({ preview, showAPIAccess, canDevelop, confirming, busy, restoreFocus, onRestored, onAsk, onCancel, onConfirm }: RowProps) {
  const status = STATUS[preview.status];
  const removeButton = useRef<HTMLButtonElement>(null);
  const cancelButton = useRef<HTMLButtonElement>(null);
  const handBack = useRef(false);
  // The confirm takes focus on Cancel, the safe choice, and gives it back to Remove when it is dismissed.
  useEffect(() => {
    if (confirming) cancelButton.current?.focus();
    else if (handBack.current) {
      handBack.current = false;
      removeButton.current?.focus();
    }
  }, [confirming]);
  // A failed removal hands focus back once; keyed on its own so a refetch never moves focus.
  useEffect(() => {
    if (!restoreFocus) return;
    removeButton.current?.focus();
    onRestored();
  }, [restoreFocus, onRestored]);
  return (
    <li className="flex flex-wrap items-center justify-between gap-2 py-2" data-testid={`app-preview-${preview.id}`}>
      <div className="min-w-0 space-y-0.5">
        <p className="text-sm text-text-primary">Pull request #{preview.number}</p>
        <a
          href={`https://${preview.hostname}`}
          target="_blank"
          rel="noopener noreferrer"
          className="text-xs text-blue-400 hover:underline break-all"
        >
          {preview.hostname}
        </a>
        <p className="text-xs text-text-tertiary">
          <span className={status.tone}>{status.label}</span>
          {preview.commitSha && ` · ${preview.commitSha.slice(0, 7)}`}
          {expiryNote(preview.expiresAt)}
          {preview.failureReason && ` · ${preview.failureReason}`}
        </p>
        {showAPIAccess && preview.apiAccess && (
          <p className="text-xs text-text-tertiary" data-testid={`app-preview-api-access-${preview.id}`}>
            API access: {preview.apiAccess}
          </p>
        )}
      </div>
      {canDevelop && preview.status !== 'REMOVING' && !confirming && (
        <button
          type="button"
          className={secondaryButton}
          ref={removeButton}
          disabled={busy}
          onClick={onAsk}
          aria-label={`Remove the preview of pull request #${preview.number}`}
        >
          Remove
        </button>
      )}
      {confirming && (
        <fieldset className="m-0 flex min-w-0 items-center gap-2 border-0 p-0" aria-label={`Confirm removing the preview of pull request #${preview.number}`}>
          <span role="alert" className="text-xs text-amber-400">
            Its link stops working and its container is deleted.
          </span>
          <button type="button" className={secondaryButton} disabled={busy} onClick={onConfirm}>
            Confirm remove
          </button>
          <button
            type="button"
            className={secondaryButton}
            ref={cancelButton}
            disabled={busy}
            onClick={() => {
              handBack.current = true;
              onCancel();
            }}
          >
            Cancel
          </button>
        </fieldset>
      )}
    </li>
  );
}

interface ModeProps {
  readonly projectId: string;
  readonly appId: string;
  readonly mode: string;
  readonly canDevelop: boolean;
}

function ModeSelect({ projectId, appId, mode, canDevelop }: ModeProps) {
  const setMode = useSetAppPreviewMode(projectId, appId);
  return (
    <div className="space-y-1">
      <label className="block text-xs text-text-secondary" htmlFor="app-preview-mode">
        Previews
      </label>
      <select
        id="app-preview-mode"
        className="bg-surface-input border border-border-primary rounded px-2 py-1 text-sm text-text-primary"
        value={mode}
        disabled={!canDevelop || setMode.isPending}
        onChange={(event) => {
          const next = event.target.value;
          if (isMode(next)) setMode.mutate(next);
        }}
        data-testid="app-preview-mode"
      >
        <option value="off">Off</option>
        <option value="pull-requests">One per open pull request</option>
      </select>
      {setMode.error && (
        <p role="alert" className="text-xs text-red-400">
          {apiErrorMessage(setMode.error, 'The preview mode could not be saved')}
        </p>
      )}
    </div>
  );
}

interface AccessProps {
  readonly projectId: string;
  readonly appId: string;
  readonly access: Partial<AppPreviewAccess>;
}

function AccessSwitches({ projectId, appId, access }: AccessProps) {
  const setAccess = useSetAppPreviewAccess(projectId, appId);
  const current: AppPreviewAccess = {
    secrets: access.secrets ?? false,
    apiAccess: access.apiAccess ?? false,
    publicLinks: access.publicLinks ?? false,
  };
  return (
    <fieldset className="space-y-2" data-testid="app-preview-access">
      <legend className="text-xs text-text-secondary">What a preview may reach (Admin)</legend>
      {ACCESS.map(({ key, label, warning }) => (
        <div key={key} className="space-y-0.5">
          <label className="flex items-center gap-2 text-sm text-text-primary">
            <input
              type="checkbox"
              checked={current[key]}
              disabled={setAccess.isPending}
              onChange={(event) => setAccess.mutate({ ...current, [key]: event.target.checked })}
              aria-describedby={`app-preview-access-${key}`}
            />
            {label}
          </label>
          <p id={`app-preview-access-${key}`} className="text-xs text-text-tertiary pl-6">
            {warning}
          </p>
        </div>
      ))}
      <p className="text-xs text-text-tertiary">
        Variables a preview runs with are set under <a className="text-blue-400 hover:underline" href="#app-preview-variables">Preview variables</a>.
      </p>
      {setAccess.error && (
        <p role="alert" className="text-xs text-red-400">
          {apiErrorMessage(setAccess.error, 'The change could not be saved')}
        </p>
      )}
    </fieldset>
  );
}
