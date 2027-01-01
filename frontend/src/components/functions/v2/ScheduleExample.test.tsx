import { describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { api } from '../../../api/client';
import { DeployForm } from './DeployForm';
import { blankDraft, setContent, withId, withScheduleExample } from './functionDraft';
import { addChoices } from '../../services/v2/add/addModel';

vi.mock('../../../hooks/useProjectRole', async (original) => (await import('../../../test/projectRole')).asOwner(original));
vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));
const mount = (databaseType: string, more = {}) => {
  vi.clearAllMocks();
  vi.mocked(api.get).mockImplementation(((url: string) => Promise.resolve({ data: url === '/provision/p1' ? { projectId: 'p1', databaseType, status: 'ACTIVE', ...more } : [] })) as never);
  vi.mocked(api.post).mockResolvedValue({ data: { id: 'nightly', name: 'Nightly' } } as never);
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><MemoryRouter><DeployForm projectId="p1" editing={null} onNew={vi.fn()} onDone={() => undefined} onOpen={() => undefined} /></MemoryRouter></QueryClientProvider>);
};
const code = () => screen.getByTestId('fn-code-input') as HTMLTextAreaElement;
const example = () => screen.findByRole('button', { name: 'Run on a schedule' });

describe('a function on a schedule', () => {
  test('the example is one click away, follows the ID typed after it and is what gets deployed', async () => {
    mount('POSTGRESQL');
    await userEvent.click(await example());
    await userEvent.type(screen.getByLabelText('ID (slug)'), 'nightly');
    await userEvent.type(screen.getByLabelText('Display name'), 'Nightly');
    expect(code().value).toContain('moduleName: "nightly"');
    await userEvent.click(screen.getByRole('button', { name: 'Deploy' }));
    await waitFor(() => expect(api.post).toHaveBeenCalled());
    expect(JSON.stringify(vi.mocked(api.post).mock.calls[0][1])).toContain('cronJobs');
  });
  test('code already written is never replaced', async () => {
    mount('POSTGRESQL');
    await example();
    await userEvent.type(code(), '// mine');
    expect(screen.queryByRole('button', { name: 'Run on a schedule' })).toBeNull();
  });
  test.each([['MYSQL', {}], ['', { noDatabase: true }]])('not offered where it cannot run: %s', async (type, more) => {
    mount(type, more);
    await waitFor(() => expect(api.get).toHaveBeenCalledWith('/provision/p1'));
    await new Promise((r) => setTimeout(r, 50));
    expect(screen.queryByRole('button', { name: 'Run on a schedule' })).toBeNull();
  });
  test.each([['POSTGRESQL', false, true], ['POSTGRESQL', true, false], ['MYSQL', false, false]])('Add service promises it only there: %s noDatabase=%s', (databaseType, noDatabase, promised) => {
    const s = { project: { databaseType, noDatabase, status: 'ACTIVE' }, functionsOffered: true, canDevelop: true } as never;
    const detail = addChoices(s).find((c) => c.kind === 'functions')!.detail;
    expect(/schedule/.test(detail)).toBe(promised);
  });
});

describe('the example after somebody edited it', () => {
  const edited = (d: ReturnType<typeof blankDraft>) => setContent(d, 0, d.files[0].content.replace('minutes: 5', 'minutes: 10'));
  test('minutes changed before the ID is typed: the job names this function', () => {
    const d = withId(edited(withScheduleExample(blankDraft())), 'nightly');
    expect(d.files[0].content).toContain('moduleName: "nightly"');
    expect(d.files[0].content).toContain('minutes: 10');
  });
  test('ID changed after an edit, emptied and typed again: the job follows', () => {
    let d = edited(withScheduleExample(withId(blankDraft(), 'nightly')));
    for (const id of ['', 'c', 'cleanup']) d = withId(d, id);
    expect(d.files[0].content).toContain('moduleName: "cleanup"');
  });
  test('own code that names another function is never touched', () => {
    const own = 'crons.interval("a", { minutes: 5 }, { moduleName: "report", exportName: "default" }, {});';
    let d = setContent(blankDraft(), 0, own);
    for (const id of ['r', 'report', 'report-2']) d = withId(d, id);
    expect(d.files[0].content).toBe(own);
  });
});
