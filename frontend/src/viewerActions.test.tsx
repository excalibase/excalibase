import { describe, test, expect, vi, beforeEach } from 'vitest';
import type { ReactElement } from 'react';
import { render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { api } from './api/client';
import { useAuthStore } from './stores/auth-store';
import { roleAnswers } from './test/projectRole';
import { MinorUpgradeCard } from './components/MinorUpgradeCard';
import { LifecycleCard } from './components/project/v2/settings/LifecycleCard';
import { DangerCard } from './components/project/v2/settings/DangerCard';
import { DangerZone } from './pages/SettingsPage';
import { SdkKeysV2 } from './components/project/v2/SdkKeysV2';
import { RealtimeV2 } from './components/project/v2/RealtimeV2';
import { PerformanceV2 } from './components/project/v2/monitoring/PerformanceV2';
import { CorsOriginsCard } from './components/CorsOriginsCard';
import { FunctionEgressCard } from './components/FunctionEgressCard';
import { AiActivityFeed } from './components/AiActivityFeed';
import { AuthSettingsSections } from './pages/AuthSettingsPage';
import { DeployForm } from './components/functions/v2/DeployForm';
import { RegistryCredentials } from './components/containers/RegistryCredentials';
import { AppDomains } from './components/containers/AppDomains';
import { AppDiskCard } from './components/containers/AppDiskCard';
import { AutoDeployCard } from './components/containers/AutoDeployCard';
import { ContainersPage } from './pages/ContainersPage';
import { S3AccessPanel } from './components/storage/S3AccessPanel';
import { ResumeButton } from './pages/home/ResumeButton';
import userEvent from '@testing-library/user-event';
import { CollectionSidebar } from './components/documents/CollectionSidebar';
import { StorageAccessTab } from './components/services/v2/storage/StorageAccessTab';
import { TableView } from './components/services/v2/data/TableView';
import { ContainerTemplatesPage } from './pages/ContainerTemplatesPage';
import { InstanceDetailPage } from './pages/InstanceDetailPage';
import { ContainerPipelinePage } from './pages/ContainerPipelinePage';
import { ContainerFormPage } from './pages/ContainerFormPage';
import { RolesView } from './components/services/v2/more/RolesView';
import { ExtensionsView } from './components/services/v2/more/ExtensionsView';
import { PoliciesView } from './components/services/v2/more/PoliciesView';
import { TriggersView } from './components/services/v2/more/TriggersView';
import { FunctionsView } from './components/services/v2/more/FunctionsView';
import { MigrationsView } from './components/services/v2/more/MigrationsView';
import { MongoUsersView } from './components/services/v2/more/MongoUsersView';
import { SnapshotsView } from './components/services/v2/more/SnapshotsView';
import { IndexesPanel } from './components/documents/IndexesPanel';
import { DocumentList } from './components/documents/DocumentList';
import { AddServiceButton } from './components/services/v2/AddService';
import { useProjectServices } from './components/services/v2/useProjectServices';
import type { App } from './api/apps';
import type { DatabaseInstance } from './types';
import type { Bucket } from './hooks/useStorage';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const project = { projectId: 'p1', orgId: 'o1', status: 'ACTIVE', tier: 'STANDARD', postgresVersion: '17' } as DatabaseInstance;
const pendingDeletion = { ...project, status: 'PENDING_DELETION' } as DatabaseInstance;
const app = { id: 'a1', projectId: 'p1', name: 'web', image: 'nginx:1', env: [], port: 80, replicas: 1, version: 1, disk: { mountPath: '/data', size: '1Gi' }, status: 'ACTIVE' } as unknown as App & { disk: { mountPath: string; size: string } };
const collectionRef = { projectId: 'p1', database: 'shop', collection: 'users' };

const ANSWERS: ReadonlyArray<readonly [RegExp, unknown]> = [
  [/\/config$/, { deploymentMode: 'cloud', features: { authoauth: true, apphosting: true, s3: true }, appHosting: true }],
  [/sdk-keys/, { keys: [{ id: 7, keyPrefix: 'abc', keyType: 'publishable', name: 'web app', createdAt: '2026-09-27T01:00:00Z' }] }],
  [/realtime\/tables/, [{ schema: 'public', table: 'orders', enabled: false }]],
  [/\/performance\//, Object.assign(new Error('off'), { response: { data: { hint: 'pg_stat_statements' } } })],
  [/\/cors/, { allowWildcard: true, allowedOrigins: [] }],
  [/egress/, { hosts: ['api.example.test'], defaults: [] }],
  [/ai-activity/, { calls: [{ id: 1, tool: 'list_tables', status: 'ok', tokenName: 'MCP', userId: 'u1', at: '2026-10-06T01:00:00Z', mine: true, tokenId: 'h' }] }],
  [/auth-settings/, { siteUrl: 'https://app.example.test', requireEmailVerification: false, redirectUrls: [], allowNewUsers: true }],
  [/auth-providers/, { providers: [] }],
  [/auth-hooks/, { secretSet: false, canChange: false, hooks: [] }],
  [/registry-credentials/, ['ghcr.io']],
  [/domains/, [{ id: 'd1', hostname: 'shop.example.test', status: 'pending', consecutiveFailures: 0, cnameTarget: 't' }]],
  [/\/disk$/, { mountPath: '/data', size: '1Gi', sizeBytes: 1073741824, planMax: '5Gi', planMaxBytes: 5368709120, overPlan: false }],
  [/s3-keys/, { keys: [{ id: 'k1', projectId: 'p1', name: 'nas', accessKeyId: 'AK', buckets: [], read: true, write: false, delete: false, createdAt: '2026-10-01T00:00:00Z' }], endpoint: 'e', region: 'r' }],
  [/\/permissions/, { tables: [], functions: [], functionPermissions: [], roles: [] }],
  [/\/schema\/p1\/roles/, [{ name: 'reporting', login: true, superuser: false, createDb: false, createRole: false, connLimit: -1 }]],
  [/\/schema\/p1\/extensions/, [{ name: 'vector', installedVersion: null, defaultVersion: '1', comment: '', canDisable: true }]],
  [/\/schema\/p1\/policies/, [{ name: 'own', table: 'orders', command: 'SELECT', roles: 'public', using: 'true', withCheck: '' }]],
  [/\/schema\/p1\/tables$/, [{ name: 'orders', schema: 'public', type: 'BASE TABLE' }]],
  [/\/schema\/p1\/triggers/, [{ name: 't1', table: 'orders', event: 'INSERT', timing: 'AFTER', function: 'f', enabled: true }]],
  [/\/schema\/p1\/functions/, [{ name: 'f', schema: 'public', argTypes: '', returnType: 'void', language: 'sql', volatility: 'VOLATILE', definition: 'x' }]],
  [/documentdb\/users/, { users: [{ username: 'reporting', role: 'read' }], limit: 5 }],
  [/\/indexes$/, { indexes: [{ name: 'email_1', key: { email: 1 } }] }],
  [/documents/, { documents: [{ _id: '1', a: 1 }], count: 1 }],
  [/\/migrations/, []],
  [/\/apps\/a1\/deploys/, [{ id: 'd1', projectId: 'p1', appId: 'a1', revision: 1, status: 'succeeded', image: 'nginx:1', createdAt: '2026-10-01T00:00:00Z' }]],
  [/\/apps\/a1$/, { id: 'a1', projectId: 'p1', name: 'web', image: 'nginx:1', env: [], port: 80, replicas: 1, version: 1, status: 'ACTIVE' }],
  [/\/apps$|\/apps\/$/, []],
  [/logs/, { lines: [] }],
  [/\/functions/, []],
  [/collections/, { collections: [{ name: 'users' }] }],
  [/app-templates/, [{ id: 'web', name: 'Web', summary: 's', needsPrivateNetwork: false, needsDatabase: false, apps: [{ name: 'web', image: 'i', internal: false, port: 80, replicas: 1, env: [] }], fit: { plan: 'FREE', appsNeeded: 1, appsHeld: 0, appsAllowed: 2, diskBytes: 0, diskCapBytes: 0, appCpu: '1', appMemory: '1Gi', privateNetworkOn: false, canTurnOnPrivateNetwork: false, databaseReady: true, refusals: [] } }]],
  [/\/columns/, [{ name: 'id', type: 'int4', nullable: false }]],
  [/\/rows/, { data: [], rows: [], columns: ['id'], total: 0, count: 0 }],
  [/\/provision\/p1$/, { databaseType: 'postgresql', createdAt: '2026-12-01T00:00:00Z', updatedAt: '2026-12-01T00:00:00Z' }],
  [/backup/, { backups: [] }],
  [/buckets|\/sites/, []],
];

function answer(url: string): unknown {
  const found = ANSWERS.find(([pattern]) => pattern.test(url));
  if (found?.[1] instanceof Error) throw found[1];
  return found ? found[1] : [];
}

function Services() {
  const services = useProjectServices('p1');
  return services.loading ? null : <><p>loaded</p><AddServiceButton services={services} /></>;
}

type Need = 'developer' | 'admin' | 'owner';
type Control = readonly [string, RegExp];
interface Case {
  readonly name: string;
  readonly need: Need;
  readonly node: ReactElement;
  readonly controls: readonly Control[];
  // The address the page is opened at, when it reads more than the project id from it.
  readonly path?: string;
  // Buttons of this case that are hidden by their parent in the app, so are not the gate's to turn off.
  readonly parentHides?: RegExp;
  // Brings the controls on screen, such as opening a tab.
  readonly open?: () => Promise<void>;
}

const button = (name: RegExp): Control => ['button', name];

const CASES: readonly Case[] = [
  { name: 'patch upgrade', need: 'admin', node: <MinorUpgradeCard project={project} />, controls: [button(/upgrade to newest patch/i)] },
  { name: 'pause', need: 'admin', node: <LifecycleCard project={project} />, controls: [button(/pause project/i)] },
  { name: 'resume', need: 'admin', node: <LifecycleCard project={{ ...project, status: 'PAUSED' }} />, controls: [button(/resume project/i)] },
  { name: 'cancel deletion', need: 'owner', node: <DangerCard project={pendingDeletion} protectedFromDeletion={false} onDelete={() => {}} deleting={false} deleteError={null} />, controls: [button(/cancel deletion/i)] },
  { name: 'cancel deletion (database panel)', need: 'owner', node: <DangerZone project={pendingDeletion} protectedFromDeletion={false} onDelete={() => {}} deleting={false} deleteError={null} />, controls: [button(/cancel deletion/i)] },
  { name: 'API keys', need: 'developer', node: <SdkKeysV2 />, controls: [button(/generate key/i), button(/^revoke$/i)] },
  { name: 'realtime', need: 'developer', node: <RealtimeV2 />, controls: [button(/^enable all$/i), ['switch', /public\.orders/]] },
  { name: 'performance statistics', need: 'admin', node: <PerformanceV2 />, controls: [button(/enable pg_stat_statements/i)] },
  { name: 'allowed origins', need: 'developer', node: <CorsOriginsCard projectId="p1" />, controls: [button(/stop allowing every origin/i)] },
  { name: 'outbound hosts', need: 'developer', node: <FunctionEgressCard projectId="p1" />, controls: [['textbox', /host/i]] },
  { name: 'AI activity', need: 'developer', node: <AiActivityFeed projectId="p1" />, controls: [button(/revoke/i)] },
  { name: 'sign-in settings', need: 'admin', node: <AuthSettingsSections />, controls: [['textbox', /site url/i], button(/^save$/i), ['checkbox', /new users/i]] },
  { name: 'function deploy', need: 'developer', node: <DeployForm projectId="p1" editing={null} onNew={() => {}} onDone={() => {}} />, controls: [button(/add file/i), ['textbox', /id \(slug\)/i]] },
  { name: 'registry logins', need: 'developer', node: <RegistryCredentials projectId="p1" />, controls: [button(/remove/i), ['textbox', /^registry$/i]] },
  { name: 'app domains', need: 'developer', node: <AppDomains projectId="p1" appId="a1" />, controls: [button(/remove/i), ['textbox', /domain/i]] },
  { name: 'app disk', need: 'developer', node: <AppDiskCard app={app} />, controls: [button(/refresh/i)] },
  { name: 'auto-deploy', need: 'developer', node: <AutoDeployCard app={app} />, controls: [['checkbox', /auto-deploy/i]] },
  { name: 'S3 keys', need: 'admin', node: <S3AccessPanel projectId="p1" buckets={[]} />, controls: [button(/^revoke$/i), ['textbox', /name/i]] },
  { name: 'roles', need: 'developer', node: <RolesView project={project} />, controls: [button(/new role/i), button(/drop role reporting/i)] },
  { name: 'extensions', need: 'developer', node: <ExtensionsView project={project} />, controls: [button(/enable vector/i)] },
  { name: 'row-level security', need: 'developer', node: <PoliciesView project={project} />, controls: [button(/new policy/i), button(/enable rls on orders/i), button(/drop policy own/i)] },
  { name: 'triggers', need: 'developer', node: <TriggersView project={project} />, controls: [button(/new trigger/i), button(/drop trigger t1/i)] },
  { name: 'database functions', need: 'developer', node: <FunctionsView project={project} />, controls: [button(/new function/i), button(/^drop f/i)] },
  { name: 'migrations', need: 'developer', node: <MigrationsView project={project} />, controls: [button(/new migration/i)] },
  { name: 'Mongo users', need: 'admin', node: <MongoUsersView project={{ ...project, documentDb: true }} />, controls: [button(/create user/i), button(/rotate password/i), button(/delete reporting/i)] },
  { name: 'snapshot download', need: 'admin', node: <SnapshotsView project={project} />, controls: [button(/download snapshot/i)] },
  { name: 'document indexes', need: 'developer', node: <IndexesPanel collectionRef={collectionRef} />, controls: [button(/create index/i), button(/drop index email_1/i)] },
  { name: 'collections', need: 'developer', node: <CollectionSidebar projectId="p1" databases={['shop']} database="shop" collection="" onDatabase={() => {}} onCollection={() => {}} />, controls: [['textbox', /new collection name/i], button(/drop collection users/i)] },
  { name: 'bucket S3 keys', need: 'admin', parentHides: /^(add role|save access)$/i, node: <StorageAccessTab projectId="p1" bucket={{ name: 'photos', public: false } as Bucket} canWrite={true} created={null} onCreated={() => {}} />, controls: [button(/revoke nas/i)] },
  { name: 'insert a row', need: 'developer', node: <TableView projectId="p1" table="orders" schema="public" mysql={false} onDropped={() => {}} />, controls: [button(/insert row/i)] },
  { name: 'template deploy', need: 'developer', node: <ContainerTemplatesPage />, controls: [button(/^deploy$/i)] },
  { name: 'backup from the overview page', need: 'admin', node: <InstanceDetailPage />, controls: [button(/trigger backup/i)], open: async () => userEvent.click(await screen.findByRole('button', { name: /^backups$/i })) },
  { name: 'pipeline', need: 'developer', node: <ContainerPipelinePage />, path: '/project/:projectId/containers/:appId/pipeline', controls: [['checkbox', /auto-deploy/i], button(/^redeploy/i)] },
  { name: 'new container form', need: 'developer', node: <ContainerFormPage />, controls: [['textbox', /image/i]] },
  { name: 'documents', need: 'developer', node: <DocumentList collectionRef={collectionRef} />, controls: [button(/insert document/i), button(/edit document/i), button(/delete document/i)] },
];

// Buttons that only read or move about; anything else still enabled for a Viewer is a write that got through.
const READS = /^(users$|github actions|gitlab ci|jenkins|any ci|overview|credentials|backups|logs|columns|filter|export|sort|columns|api access|copy|details|hide|show|reveal|view|apply|find|run query|reset query|previous|next|refresh rows|refresh list|reset|use new database)|copy (settings|callback)|→/i;

function show(role: string, node: ReactElement, path = '/project/:projectId') {
  vi.mocked(api.get).mockImplementation(roleAnswers(role, answer) as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[path.replace(':projectId', 'p1').replace(':appId', 'a1')]}>
        <Routes><Route path={path} element={node} /></Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

const off = (element: Element) => element.matches(':disabled');
const gatedOff = (element: Element) => element.closest('fieldset[disabled]') !== null || element.getAttribute('title')?.includes('Viewer') === true;

async function controlsOf(controls: readonly Control[]) {
  const found: HTMLElement[] = [];
  for (const [role, name] of controls) found.push(...await screen.findAllByRole(role, { name }));
  return found;
}

beforeEach(() => {
  vi.clearAllMocks();
  useAuthStore.getState().setAuth({ id: 'u1', username: 'dev', email: 'd@x.test', role: 'user' });
});

describe.each(CASES)('$name', ({ need, node, controls, open, path, parentHides }) => {
  test('a Viewer is offered no write, and is told why', async () => {
    const { container } = show('viewer', node, path);
    await open?.();
    await controlsOf(controls);
    await waitFor(() => expect([...screen.queryAllByText(/You are a Viewer on this project/), ...screen.queryAllByTitle(/You are a Viewer on this project/)]).not.toEqual([]));
    for (const element of await controlsOf(controls)) expect(element).toBeDisabled();
    const live = [...container.querySelectorAll('button')].filter((b) => !off(b));
    expect(live.map((b) => b.getAttribute('aria-label') ?? b.textContent ?? '').filter((label) => !READS.test(label.trim()) && !parentHides?.test(label.trim()))).toEqual([]);
  });

  test(`the ${need} rung is offered it`, async () => {
    show(need, node, path);
    await open?.();
    await controlsOf(controls);
    await waitFor(async () => expect((await controlsOf(controls)).filter(gatedOff)).toEqual([]));
    expect(screen.queryByText(/needs the .* role/)).not.toBeInTheDocument();
  });

  if (need !== 'developer') {
    test(`the rung below ${need} is not offered it`, async () => {
      show(need === 'owner' ? 'admin' : 'developer', node, path);
      await open?.();
      await controlsOf(controls);
      await screen.findAllByText(new RegExp(`needs the ${need} role`, 'i'));
      for (const element of await controlsOf(controls)) expect(element).toBeDisabled();
    });
  }
});

// Links and buttons that are absent, not disabled, for a Viewer.
describe('secret API keys', () => {
  test.each([['developer', true], ['admin', false]] as const)('for a %s the secret type is off: %s', async (role, disabled) => {
    show(role, <SdkKeysV2 />);
    await waitFor(() => expect(screen.getByRole('button', { name: /generate key/i })).toBeEnabled());
    const secret = screen.getByRole('option', { name: /secret/i });
    expect(secret.matches(':disabled')).toBe(disabled);
  });
});

describe('resume from the home list', () => {
  const resume = <ResumeButton projectId="p1" name="shop" />;

  test.each(['viewer', 'developer'])('a %s is not offered it', async (role) => {
    show(role, resume);
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs'));
    expect(screen.queryByRole('button', { name: /resume shop/i })).not.toBeInTheDocument();
  });

  test('an Admin is offered it', async () => {
    show('admin', resume);
    expect(await screen.findByRole('button', { name: /resume shop/i })).toBeEnabled();
  });
});

describe.each<[string, ReactElement, string, RegExp]>([
  ['+ Add service', <Services key="s" />, 'loaded', /add service/i],
  ['new container and templates', <ContainersPage key="c" />, 'No containers yet', /^(new|new container|templates|start from a template)$/i],
])('%s', (_name, node, ready, link) => {
  test('a Viewer is not offered it', async () => {
    show('viewer', node);
    await screen.findByText(ready);
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/orgs'));
    expect(screen.queryByRole('link', { name: link })).not.toBeInTheDocument();
  });

  test('a Developer is offered it', async () => {
    show('developer', node);
    expect((await screen.findAllByRole('link', { name: link })).length).toBeGreaterThan(0);
  });
});
