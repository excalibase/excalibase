import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { WorkflowEditorPage } from './WorkflowEditorPage';
import { api } from '../../../../api/client';
import { plane } from '../../../services/v2/dbTabTestKit';
import { editorText, typeIntoEditor } from '../../../../test/codemirror';
import { BASE, resetWorkflows } from './testKit';
import { renderAt } from './render';
import { run, SOURCE, workflow } from './fixtures';

vi.mock('../../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const open = (path = '/project/p1/workflows/wf_1') => renderAt(
  <WorkflowEditorPage />, path.endsWith('/new') ? '/project/:projectId/workflows/new' : '/project/:projectId/workflows/:workflowId', path);

const editor = async () => {
  const host = await screen.findByTestId('workflow-source');
  await screen.findByRole('button', { name: 'Check' });
  return host;
};

beforeEach(() => resetWorkflows());

describe('Workflow editor', () => {
  test('shows the saved definition', async () => {
    open();
    const host = await editor();
    await waitFor(() => expect(editorText(host)).toBe(SOURCE));
    expect(screen.getByRole('heading', { level: 1, name: 'Daily report' })).toBeInTheDocument();
  });

  test('Check lists every problem with its line', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { valid: false, problems: [{ line: 4, path: 'tasks[0].type', message: 'unknown type' }] } } as never);
    open();
    await editor();
    await userEvent.click(screen.getByRole('button', { name: 'Check' }));
    expect(await screen.findByTestId('workflow-problems')).toHaveTextContent('Line 4, tasks[0].type: unknown type');
    expect(api.post).toHaveBeenCalledWith(`${BASE}/workflows/validate`, { source: SOURCE });
  });

  test('Check says a good definition is good', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { valid: true, tasks: [{ key: 'hello', type: 'log' }] } } as never);
    open();
    await editor();
    await userEvent.click(screen.getByRole('button', { name: 'Check' }));
    expect(await screen.findByTestId('workflow-valid')).toHaveTextContent('1 task');
  });

  test('saving a change stores a revision', async () => {
    open();
    const host = await editor();
    await waitFor(() => expect(editorText(host)).toBe(SOURCE));
    expect(screen.getByRole('button', { name: 'Save' })).toBeDisabled();
    const changed = SOURCE.replace('hi', 'bye');
    typeIntoEditor(host, changed);
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(api.put).toHaveBeenCalledWith(`${BASE}/workflows/wf_1`, { source: changed });
  });

  test('a refused save shows the problems and keeps the text', async () => {
    vi.mocked(api.put).mockRejectedValue({ response: { status: 400, data: { valid: false, error: 'invalid', problems: [{ line: 2, path: '', message: 'bad line' }] } } });
    open();
    const host = await editor();
    await waitFor(() => expect(editorText(host)).toBe(SOURCE));
    typeIntoEditor(host, 'nonsense');
    await userEvent.click(screen.getByRole('button', { name: 'Save' }));
    expect(await screen.findByTestId('workflow-problems')).toHaveTextContent('Line 2: bad line');
    expect(editorText(host)).toBe('nonsense');
  });

  test('a new workflow starts from an example and opens once created', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: workflow({ id: 'wf_9' }) } as never);
    open('/project/p1/workflows/new');
    const host = await editor();
    const example = editorText(host);
    expect(example).toContain('tasks:');
    await userEvent.click(screen.getByRole('button', { name: 'Create' }));
    expect(api.post).toHaveBeenCalledWith(`${BASE}/workflows/`, { source: example });
    expect(await screen.findByText('saved page')).toBeInTheDocument();
  });

  test('revisions can be compared with the current one', async () => {
    open();
    await editor();
    await userEvent.click(await screen.findByRole('button', { name: 'Compare revision 1' }));
    const diff = await screen.findByTestId('workflow-diff');
    expect(diff).toHaveTextContent('- message: hello');
    expect(diff).toHaveTextContent('+ message: hi');
  });

  test('Run asks for the typed inputs and opens the run', async () => {
    plane.routes[`${BASE}/workflows/wf_1`] = { ...workflow(), source: SOURCE, definition: { id: 'daily', inputs: [
      { id: 'day', type: 'STRING', required: true }, { id: 'count', type: 'INT', default: 5 }, { id: 'dry', type: 'BOOL' },
    ], tasks: [] } };
    vi.mocked(api.post).mockResolvedValue({ data: run({ id: 'wfx_9' }) } as never);
    open();
    await editor();
    await userEvent.click(await screen.findByRole('button', { name: 'Run' }));
    const dialog = await screen.findByRole('dialog');
    await userEvent.type(within(dialog).getByLabelText('day (STRING, required)'), 'monday');
    await userEvent.click(within(dialog).getByRole('button', { name: 'Start run' }));
    expect(api.post).toHaveBeenCalledWith(`${BASE}/workflows/wf_1/executions`, { inputs: { day: 'monday' } },
      { headers: { 'Idempotency-Key': expect.any(String) } });
    expect(await screen.findByText('run page')).toBeInTheDocument();
  });

  test('a refused run says why in the dialog', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { status: 409, data: { error: 'workflow is at its concurrency limit' } } });
    open();
    await editor();
    await userEvent.click(await screen.findByRole('button', { name: 'Run' }));
    await userEvent.click(await screen.findByRole('button', { name: 'Start run' }));
    expect(await screen.findByText('workflow is at its concurrency limit')).toBeInTheDocument();
  });

  test('deleting asks for the workflow id first', async () => {
    open();
    await editor();
    await userEvent.click(await screen.findByRole('button', { name: 'Delete' }));
    await userEvent.type(screen.getByRole('textbox', { name: /type/i }), 'daily');
    await userEvent.click(screen.getByRole('button', { name: 'Delete workflow' }));
    expect(api.delete).toHaveBeenCalledWith(`${BASE}/workflows/wf_1`);
    expect(await screen.findByText('list page')).toBeInTheDocument();
  });

  test('a viewer reads the definition and can check it, nothing more', async () => {
    resetWorkflows('viewer');
    open();
    await editor();
    expect(await screen.findByTestId('workflows-read-only')).toBeInTheDocument();
    for (const name of ['Save', 'Run', 'Delete']) expect(screen.queryByRole('button', { name })).not.toBeInTheDocument();
  });
});
