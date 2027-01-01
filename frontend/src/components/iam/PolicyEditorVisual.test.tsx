import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { PolicyEditor } from './PolicyEditor';
import { api } from '../../api/client';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const DEPLOY = 'app:Deploy';
const READ_DB = 'database:Get';
const DOCUMENT = 'Policy document';
const SECOND = 'Statement 2';
const NAME = 'Policy name';
const SAVE = 'Save policy';
const OTHER = 'Other resource';
const REMOVE_FIRST = 'Remove statement 1';
const VISUAL = 'Visual';
const TYPED = 'project/prj-q';
const actions = [DEPLOY, 'app:Get', READ_DB];
const projects = [
  { id: 'prj-a', orgId: 'o1', name: 'Shop', status: 'ACTIVE', createdAt: '', services: [] },
  { id: 'prj-z', orgId: 'other-org', name: 'Elsewhere', status: 'ACTIVE', createdAt: '', services: [] },
];

function renderEditor() {
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
      <PolicyEditor orgId="o1" onClose={vi.fn()} />
    </QueryClientProvider>,
  );
}

const sent = () => vi.mocked(api.post).mock.calls[0][1];
const json = () => (screen.getByLabelText(DOCUMENT) as HTMLTextAreaElement).value;
const firstStatement = () => screen.getByRole('group', { name: 'Statement 1' });

describe('PolicyEditor, Visual and JSON', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    vi.mocked(api.get).mockImplementation((url: string) =>
      Promise.resolve({ data: url === '/projects' ? projects : { actions } }) as never);
    vi.mocked(api.post).mockResolvedValue({ data: {} } as never);
  });

  test('a policy built on the Visual tab is what is saved and what the JSON tab shows', async () => {
    const u = userEvent.setup();
    renderEditor();
    await u.type(screen.getByLabelText(NAME), 'deployers');
    await u.selectOptions(within(firstStatement()).getByLabelText('Effect'), 'deny');
    await u.click(within(firstStatement()).getByRole('button', { name: 'Remove project:Get' }));
    await u.selectOptions(within(firstStatement()).getByLabelText('Service'), 'app');
    await u.click(await within(firstStatement()).findByRole('checkbox', { name: DEPLOY }));
    await u.selectOptions(await within(firstStatement()).findByLabelText('Add resource'), 'project/prj-a/*');
    const built = { version: 1, statements: [{ effect: 'deny', actions: [DEPLOY], resources: ['project/prj-a/*'] }] };

    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    expect(JSON.parse(json())).toEqual(built);
    await u.click(screen.getByRole('button', { name: SAVE }));
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    expect(sent()).toEqual({ name: 'deployers', document: built });
  });

  test('a project being removed is not offered as a resource; one that can still be brought back is', async () => {
    const inState = (id: string, name: string, status: string) => ({ ...projects[0], id, name, status });
    vi.mocked(api.get).mockImplementation((url: string) =>
      Promise.resolve({ data: url === '/projects' ? [...projects, inState('prj-d', 'Removed', 'DELETING'), inState('prj-w', 'Waiting', 'PENDING_DELETION')] : { actions } }) as never);
    renderEditor();
    const picker = await within(firstStatement()).findByLabelText('Add resource');
    await waitFor(() => expect(within(picker).getAllByRole('option', { name: /Waiting/ })).not.toHaveLength(0));
    expect(within(picker).queryByRole('option', { name: /Removed/ })).toBeNull();
  });

  test('an edit on the JSON tab shows on the Visual tab', async () => {
    const u = userEvent.setup();
    renderEditor();
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    await u.clear(screen.getByLabelText(DOCUMENT));
    await u.click(screen.getByLabelText(DOCUMENT));
    await u.paste(JSON.stringify({ version: 1, statements: [{ effect: 'deny', actions: [READ_DB], resources: [TYPED] }] }));
    await u.click(screen.getByRole('tab', { name: VISUAL }));
    expect(within(firstStatement()).getByLabelText('Effect')).toHaveValue('deny');
    expect(within(firstStatement()).getByRole('button', { name: `Remove ${READ_DB}` })).toBeInTheDocument();
    expect(within(firstStatement()).getByRole('button', { name: `Remove ${TYPED}` })).toBeInTheDocument();
  });

  test('invalid JSON keeps the JSON tab, with the reason', async () => {
    const u = userEvent.setup();
    renderEditor();
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    await u.clear(screen.getByLabelText(DOCUMENT));
    await u.click(screen.getByLabelText(DOCUMENT));
    await u.paste('{oops');
    await u.click(screen.getByRole('tab', { name: VISUAL }));
    expect(screen.getByRole('alert')).toHaveTextContent('not valid JSON');
    expect(screen.getByRole('tab', { name: 'JSON' })).toHaveAttribute('aria-selected', 'true');
    expect(json()).toBe('{oops');
  });

  test('the action list is searchable, and only this org’s projects are offered', async () => {
    const u = userEvent.setup();
    renderEditor();
    const first = firstStatement();
    await u.selectOptions(await within(first).findByLabelText('Service'), 'app');
    await u.type(within(first).getByLabelText('Search actions'), 'depl');
    expect(within(first).getByRole('checkbox', { name: DEPLOY })).toBeInTheDocument();
    expect(within(first).queryByRole('checkbox', { name: 'app:Get' })).not.toBeInTheDocument();
    await waitFor(() => expect(within(first).getByRole('option', { name: 'Shop: the project' })).toBeInTheDocument());
    expect(within(first).queryByRole('option', { name: /Elsewhere/ })).not.toBeInTheDocument();
  });

  test('a resource the list does not offer can be typed, and statements added and removed', async () => {
    const u = userEvent.setup();
    renderEditor();
    await u.click(screen.getByRole('button', { name: 'Add statement' }));
    const second = screen.getByRole('group', { name: SECOND });
    await u.type(within(second).getByLabelText(OTHER), 'project/prj-a/database/k/bucket/logs');
    await u.click(within(second).getByRole('button', { name: 'Add' }));
    expect(within(second).getByRole('button', { name: 'Remove project/prj-a/database/k/bucket/logs' })).toBeInTheDocument();
    await u.click(screen.getByRole('button', { name: REMOVE_FIRST }));
    expect(screen.queryByRole('group', { name: SECOND })).not.toBeInTheDocument();
    expect(within(firstStatement()).getByRole('button', { name: 'Remove project/prj-a/database/k/bucket/logs' })).toBeInTheDocument();
  });

  test('removing a statement keeps the other one’s service choice', async () => {
    const u = userEvent.setup();
    renderEditor();
    await u.click(screen.getByRole('button', { name: 'Add statement' }));
    const second = screen.getByRole('group', { name: SECOND });
    await u.selectOptions(await within(second).findByLabelText('Service'), 'database');
    await u.click(screen.getByRole('button', { name: REMOVE_FIRST }));
    expect(within(firstStatement()).getByLabelText('Service')).toHaveValue('database');
  });

  test('a catalogue that cannot be read says so and leaves the JSON tab usable', async () => {
    vi.mocked(api.get).mockRejectedValue({ response: { status: 503, data: { error: 'catalogue unavailable' } } });
    renderEditor();
    expect(await screen.findByText('catalogue unavailable')).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'JSON' })).toBeInTheDocument();
  });

  test('a new policy names no resource until one is chosen', async () => {
    const u = userEvent.setup();
    renderEditor();
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    expect(JSON.parse(json()).statements[0].resources).toEqual([]);
  });

  test('a resource typed but not added holds Save and the JSON tab', async () => {
    const u = userEvent.setup();
    renderEditor();
    await u.type(screen.getByLabelText(NAME), 'readers');
    await u.type(within(firstStatement()).getByLabelText(OTHER), TYPED);
    expect(screen.getByRole('button', { name: SAVE })).toBeDisabled();
    expect(screen.getByRole('status')).toHaveTextContent('not in the policy yet');
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    expect(screen.getByRole('tab', { name: VISUAL })).toHaveAttribute('aria-selected', 'true');
    expect(within(firstStatement()).getByLabelText(OTHER)).toHaveValue(TYPED);

    await u.click(within(firstStatement()).getByRole('button', { name: 'Add' }));
    expect(screen.getByRole('button', { name: SAVE })).toBeEnabled();
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    expect(JSON.parse(json()).statements[0].resources).toEqual([TYPED]);
  });

  test('clearing the typed text, or removing its statement, releases Save', async () => {
    const u = userEvent.setup();
    renderEditor();
    await u.type(screen.getByLabelText(NAME), 'readers');
    const other = () => within(firstStatement()).getByLabelText(OTHER);
    await u.type(other(), 'x');
    await u.clear(other());
    expect(screen.getByRole('button', { name: SAVE })).toBeEnabled();
    await u.type(other(), 'x');
    await u.click(screen.getByRole('button', { name: REMOVE_FIRST }));
    expect(screen.getByRole('button', { name: SAVE })).toBeEnabled();
  });

  test('a key written twice is neither shown on the Visual tab nor saved', async () => {
    const u = userEvent.setup();
    renderEditor();
    await u.type(screen.getByLabelText(NAME), 'two');
    await u.click(screen.getByRole('tab', { name: 'JSON' }));
    await u.clear(screen.getByLabelText(DOCUMENT));
    await u.click(screen.getByLabelText(DOCUMENT));
    await u.paste('{"version":1,"statements":[{"effect":"deny","actions":["database:Get"],"resources":["*"]}],"statements":[]}');
    await u.click(screen.getByRole('tab', { name: VISUAL }));
    expect(screen.getByRole('alert')).toHaveTextContent('written twice');
    await u.click(screen.getByRole('button', { name: SAVE }));
    expect(screen.getAllByRole('alert').at(-1)).toHaveTextContent('written twice');
    expect(api.post).not.toHaveBeenCalled();
  });
});
