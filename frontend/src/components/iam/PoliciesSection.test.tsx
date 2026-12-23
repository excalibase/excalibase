import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { PoliciesSection } from './PoliciesSection';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const DOC = { version: 1, statements: [{ effect: 'allow', actions: ['project:Get*'], resources: ['*'] }] };
const policies = [
  { id: 'Viewer', name: 'Viewer', managed: true, version: 1, denyBearing: false, document: DOC },
  { id: 'pol-1', name: 'deployers', managed: false, version: 3, denyBearing: false, document: DOC },
];
const holders = [{ kind: 'member', id: 'u1', name: 'dev', email: 'dev@x.test', scope: '*' }, { kind: 'service_account', id: 'sa1', name: 'ci', scope: 'prj-abc' }];

function mockReads(list = policies) {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/orgs/o1/iam/policies/') return Promise.resolve({ data: { policies: list } } as never);
    if (url === '/orgs/o1/iam/policies/pol-1/holders') return Promise.resolve({ data: { holders } } as never);
    if (url === '/orgs/o1/iam/policies/Viewer/holders') return Promise.resolve({ data: { holders: [] } } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
}

function renderSection() {
  return render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
      <PoliciesSection orgId="o1" />
    </QueryClientProvider>,
  );
}

const rowOf = async (name: string) => (await screen.findByText(name)).closest('[data-testid="policy-row"]') as HTMLElement;

describe('PoliciesSection', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    mockReads();
  });

  test('lists built-in and custom policies apart, built-ins without edit or delete', async () => {
    renderSection();
    const builtIn = await rowOf('Viewer');
    const custom = await rowOf('deployers');
    expect(within(builtIn).getByText('Built-in')).toBeInTheDocument();
    expect(within(builtIn).queryByRole('button', { name: /edit|delete/i })).not.toBeInTheDocument();
    expect(within(custom).getByText('Custom')).toBeInTheDocument();
    expect(within(custom).getByRole('button', { name: /edit/i })).toBeInTheDocument();
    expect(within(custom).getByRole('button', { name: /delete/i })).toBeInTheDocument();
  });

  test('viewing a policy shows its document and who holds it', async () => {
    const u = userEvent.setup();
    renderSection();
    await u.click(within(await rowOf('deployers')).getByRole('button', { name: /view/i }));
    expect(await screen.findByTestId('policy-document')).toHaveTextContent('"actions"');
    expect(screen.getByTestId('policy-document')).toHaveTextContent('project:Get*');
    const held = await screen.findByTestId('policy-holders');
    expect(held).toHaveTextContent('dev@x.test');
    expect(held).toHaveTextContent('ci');
    expect(held).toHaveTextContent('prj-abc');
  });

  test('a policy nobody holds says so', async () => {
    const u = userEvent.setup();
    renderSection();
    await u.click(within(await rowOf('Viewer')).getByRole('button', { name: /view/i }));
    expect(await screen.findByText('Nobody holds this policy.')).toBeInTheDocument();
  });

  test('creates a custom policy from a JSON document', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockResolvedValue({ data: policies[1] } as never);
    renderSection();
    await u.click(await screen.findByRole('button', { name: /new policy/i }));
    await u.type(screen.getByLabelText('Policy name'), 'ops');
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    const editor = screen.getByLabelText('Policy document');
    await u.clear(editor);
    await u.click(editor);
    await u.paste(JSON.stringify(DOC));
    await u.click(screen.getByRole('button', { name: 'Save policy' }));
    await waitFor(() => expect(api.post).toHaveBeenCalledWith('/orgs/o1/iam/policies/', { name: 'ops', document: DOC }));
    await waitFor(() => expect(screen.queryByLabelText('Policy document')).not.toBeInTheDocument());
  });

  test('a document that is not JSON is refused before any call', async () => {
    const u = userEvent.setup();
    renderSection();
    await u.click(await screen.findByRole('button', { name: /new policy/i }));
    await u.type(screen.getByLabelText('Policy name'), 'ops');
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    await u.clear(screen.getByLabelText('Policy document'));
    await u.click(screen.getByLabelText('Policy document'));
    await u.paste('{ nope');
    await u.click(screen.getByRole('button', { name: 'Save policy' }));
    expect(await screen.findByRole('alert')).toHaveTextContent(/not valid JSON/i);
    expect(api.post).not.toHaveBeenCalled();
  });

  test('the server\'s validation error is shown and the editor stays open', async () => {
    const u = userEvent.setup();
    vi.mocked(api.post).mockRejectedValue({ response: { status: 400, data: { error: 'policy document: statements[0]: unknown action "x:Y"' } } });
    renderSection();
    await u.click(await screen.findByRole('button', { name: /new policy/i }));
    await u.type(screen.getByLabelText('Policy name'), 'ops');
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    await u.clear(screen.getByLabelText('Policy document'));
    await u.click(screen.getByLabelText('Policy document'));
    await u.paste(JSON.stringify(DOC));
    await u.click(screen.getByRole('button', { name: 'Save policy' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('policy document: statements[0]: unknown action "x:Y"');
    expect(screen.getByLabelText('Policy document')).toBeInTheDocument();
  });

  test('editing loads the document and saves it under the policy id with the name kept', async () => {
    const u = userEvent.setup();
    vi.mocked(api.put).mockResolvedValue({ data: policies[1] } as never);
    renderSection();
    await u.click(within(await rowOf('deployers')).getByRole('button', { name: /edit/i }));
    expect(screen.getByLabelText('Policy name')).toHaveValue('deployers');
    expect(screen.getByLabelText('Policy name')).toBeDisabled();
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    expect((screen.getByLabelText('Policy document') as HTMLTextAreaElement).value).toContain('project:Get*');
    await u.click(screen.getByRole('button', { name: 'Save policy' }));
    await waitFor(() => expect(api.put).toHaveBeenCalledWith('/orgs/o1/iam/policies/pol-1', { name: 'deployers', document: DOC }));
  });

  test('deleting asks first and refuses to go on without a yes', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockResolvedValue({ data: null } as never);
    renderSection();
    const row = await rowOf('deployers');
    await u.click(within(row).getByRole('button', { name: /delete/i }));
    await u.click(screen.getByTestId('modal-cancel'));
    expect(api.delete).not.toHaveBeenCalled();
    await u.click(within(row).getByRole('button', { name: /delete/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    await waitFor(() => expect(api.delete).toHaveBeenCalledWith('/orgs/o1/iam/policies/pol-1'));
  });

  test('a policy somebody holds cannot be deleted and the server says why', async () => {
    const u = userEvent.setup();
    vi.mocked(api.delete).mockRejectedValue({ response: { status: 409, data: { error: 'the policy is still attached' } } });
    renderSection();
    await u.click(within(await rowOf('deployers')).getByRole('button', { name: /delete/i }));
    await u.click(screen.getByTestId('modal-confirm'));
    expect(await screen.findByRole('alert')).toHaveTextContent('the policy is still attached');
  });

  test('a list that fails to load shows the server text', async () => {
    vi.mocked(api.get).mockRejectedValue({ response: { status: 500, data: { error: 'store down' } } });
    renderSection();
    expect(await screen.findByRole('alert')).toHaveTextContent('store down');
  });
});
