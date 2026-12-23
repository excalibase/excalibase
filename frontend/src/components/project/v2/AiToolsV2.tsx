import { useState } from 'react';
import { Link } from 'react-router-dom';
import { AiActivityFeed } from '../../AiActivityFeed';
import { Alert } from '../../ui/v2/PageParts';
import { useRouteProjectId } from '../../../hooks/useRouteProjectId';
import { useHoldSecret } from '../../../hooks/useHoldSecret';
import { useAccessTokens, useCreateAccessToken, type CreatedAccessToken, type TokenAccess } from '../../../api/accessTokens';
import { MAX_ACTIVE_KEYS, activeKeyCount } from '../../../api/accessKeys';
import { AI_TOOLS, mcpSetup, mcpUrl, type AiToolId } from '../../../utils/mcpConfig';
import { serverErrorMessage } from '../../../utils/serverError';
import { PageSection, ProjectPage } from './ProjectPage';
import { AiSetupSteps } from './AiSetupSteps';

const EXPIRY = [{ value: '30d', label: '30 days' }, { value: '90d', label: '90 days' }, { value: '365d', label: '1 year' }];
const ACCESS: readonly { id: TokenAccess; label: string }[] = [{ id: 'read', label: 'Read only' }, { id: 'write', label: 'Read and write' }];

interface Created { readonly tool: AiToolId; readonly url: string; readonly token: CreatedAccessToken }

// Let an AI coding tool work on this project over MCP, with a token bound to this project.
export function AiToolsV2() {
  const projectId = useRouteProjectId();
  const createToken = useCreateAccessToken();
  const [tool, setTool] = useState<AiToolId>('cursor');
  const [access, setAccess] = useState<TokenAccess>('read');
  const [expiresIn, setExpiresIn] = useState('90d');
  const [created, setCreated] = useState<Created | null>(null);
  const [error, setError] = useState<string | null>(null);
  // Held from the click until "I have saved it": while the request is out and while the token is on screen.
  useHoldSecret('ai-tool-token', created !== null || createToken.isPending);

  const submit = async (event: React.FormEvent) => {
    event.preventDefault();
    setError(null);
    const label = AI_TOOLS.find((option) => option.id === tool)?.label ?? tool;
    try {
      const token = await createToken.mutateAsync({ name: `${label} MCP`, access, expiresIn, projectId });
      // Only the setup panel keeps the secret; the mutation forgets it.
      createToken.reset();
      setCreated({ tool, url: mcpUrl(window.location.origin, projectId, access === 'read'), token });
    } catch (err) {
      setError(serverErrorMessage(err, 'Could not create the token'));
    }
  };

  return (
    <ProjectPage testId="connect-ai-tool-page" title="Connect your AI tool"
      description="Let an AI coding tool read this project's schema, run SQL and migrations, generate types and deploy, over MCP. It acts with a new personal access token bound to this project, never with more than your own role allows. Read only lets it look and query, never change anything.">
      {error && <Alert>{error}</Alert>}
      {created ? (
        <AiSetupSteps steps={mcpSetup(created.tool, created.url, created.token.token)} name={created.token.name} onDone={() => setCreated(null)} />
      ) : (
        <PageSection id="ai-tool-new" title="New token">
          <form onSubmit={submit} className="space-y-4 text-[13px]">
            <Choice legend="Tool" name="ai-tool" options={AI_TOOLS} value={tool} onChange={setTool} />
            <Choice legend="Access" name="ai-access" options={ACCESS} value={access} onChange={setAccess} />
            <div className="flex flex-col gap-1.5">
              <label htmlFor="ai-token-expires">Token expires</label>
              <select id="ai-token-expires" className="inp w-fit" value={expiresIn} onChange={(e) => setExpiresIn(e.target.value)}>
                {EXPIRY.map((o) => <option key={o.value} value={o.value}>{o.label}</option>)}
              </select>
            </div>
            <KeyNote />
            <button type="submit" className="pri" disabled={createToken.isPending}>Create token and show setup</button>
          </form>
        </PageSection>
      )}
      <AiActivityFeed projectId={projectId} />
    </ProjectPage>
  );
}

// The token is one of the person's access keys, of which there are only so many.
function KeyNote() {
  const tokens = useAccessTokens();
  return (
    <p data-testid="ai-token-key-note" className="text-xs text-text-secondary">
      Each press makes one of your access keys.{' '}
      {Array.isArray(tokens.data) && `You hold ${activeKeyCount(tokens.data)} of ${MAX_ACTIVE_KEYS}. `}
      To free a place, delete one under <Link to="/account/tokens" className="text-purple-400 hover:text-purple-300">Access keys</Link>.
    </p>
  );
}

interface ChoiceProps<T extends string> {
  readonly legend: string;
  readonly name: string;
  readonly options: readonly { readonly id: T; readonly label: string }[];
  readonly value: T;
  readonly onChange: (value: T) => void;
}

function Choice<T extends string>({ legend, name, options, value, onChange }: ChoiceProps<T>) {
  return (
    <fieldset className="flex flex-col gap-1.5">
      <legend className="mb-1.5">{legend}</legend>
      <div className="flex flex-wrap gap-2">
        {options.map((option) => (
          <label key={option.id} className="btn cursor-pointer">
            <input type="radio" name={name} value={option.id} checked={value === option.id} onChange={() => onChange(option.id)} />
            {option.label}
          </label>
        ))}
      </div>
    </fieldset>
  );
}
