import { useId, useState, type KeyboardEvent } from 'react';
import { connectEndpoints, curlSnippet, graphqlSnippet, sdkInstall, sdkSnippet } from '../../utils/connectSnippets';
import { cn } from '../../utils/cn';
import { CopyButton } from '../services/v2/connect/CopyRow';

const TABS = ['JavaScript', 'curl', 'GraphQL'] as const;
type Tab = (typeof TABS)[number];
export const PLACEHOLDER_KEY = 'YOUR_PUBLISHABLE_KEY';

interface Props {
  readonly apiUrl: string;
  readonly projectId: string;
  readonly table?: string;
  readonly columns?: readonly string[];
  // The table's schema: on MySQL the project's database, which names it in GraphQL.
  readonly schema?: string;
  // The key typed in the snippets: its value when made here, a placeholder when it already existed, none before step 4.
  readonly keyValue?: string;
  readonly keyReady: boolean;
  readonly called: boolean;
}

function codeFor(tab: Tab, props: Props): string {
  const key = props.keyValue ?? 'esk_pub_...';
  if (tab === 'JavaScript') return sdkSnippet(props.apiUrl, props.projectId, props.table, key, props.columns, props.schema);
  if (tab === 'curl') return curlSnippet(props.apiUrl, props.projectId, props.table, key, props.columns, props.schema);
  return graphqlSnippet(props.apiUrl, props.projectId, key, props.table, props.columns, props.schema);
}

function statusText({ called, keyReady }: Pick<Props, 'called' | 'keyReady'>): string {
  if (called) return 'Your first request arrived.';
  return keyReady ? 'Waiting for your first request…' : 'Create a key in step 4 to fill in the code';
}

// The code that makes the call, through the token exchange; it can only be copied once it holds a key.
export function TryIt(props: Props) {
  const [tab, setTab] = useState<Tab>('JavaScript');
  const base = useId();
  const tabId = (name: Tab) => `${base}-tab-${name}`;
  const move = (event: KeyboardEvent) => {
    const at = TABS.indexOf(tab);
    const next = { ArrowRight: (at + 1) % TABS.length, ArrowLeft: (at + TABS.length - 1) % TABS.length, Home: 0, End: TABS.length - 1 }[event.key];
    if (next === undefined) return;
    event.preventDefault();
    setTab(TABS[next]);
    document.getElementById(tabId(TABS[next]))?.focus();
  };
  const code = codeFor(tab, props);
  const reason = props.keyReady ? undefined : 'Available after step 4';
  const { apiUrl } = connectEndpoints(props.apiUrl, props.projectId);
  return (
    <aside aria-label="Try it" className="flex flex-col gap-3 self-start rounded-[10px] border border-border-primary bg-surface-card p-4 text-[13px]">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="font-semibold">Try it</span>
        <div role="tablist" aria-label="Language" className="flex gap-1">
          {TABS.map((name) => (
            <button key={name} id={tabId(name)} type="button" role="tab" aria-selected={tab === name} aria-controls={`${base}-panel`} tabIndex={tab === name ? 0 : -1} onKeyDown={move} onClick={() => setTab(name)} className={cn('border-b-2 px-2.5 py-2', tab === name ? 'border-[#6946e6] text-text-primary' : 'border-transparent text-text-secondary')}>{name}</button>
          ))}
        </div>
      </div>
      <div role="tabpanel" id={`${base}-panel`} aria-labelledby={tabId(tab)} className="flex flex-col gap-3">
      {tab === 'JavaScript' && (
        <div className="flex items-center gap-2">
          <code className="min-w-0 flex-1 overflow-x-auto whitespace-nowrap rounded-md border border-border-secondary bg-bg-input px-2 py-1.5">{sdkInstall}</code>
          <CopyButton value={sdkInstall} label="Copy install command" />
        </div>
      )}
      <pre className="m-0 overflow-x-auto rounded-lg border border-border-secondary bg-bg-input p-3 font-mono text-xs leading-relaxed text-text-secondary"><code data-testid="try-code">{code}</code></pre>
      </div>
      <div className="flex items-center gap-2">
        <span aria-hidden="true" className={cn('h-2 w-2 rounded-full', props.called ? 'bg-ok-text' : 'bg-warn-text')} />
        <span className="flex-1">{statusText(props)}</span>
        <CopyButton value={code} label="Copy snippet" disabledReason={reason} />
      </div>
      <div className="text-xs text-text-tertiary">Calls go to {apiUrl}. A table answers once a role may read it (step 3).</div>
    </aside>
  );
}
