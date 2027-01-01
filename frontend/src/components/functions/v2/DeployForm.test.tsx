import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { api } from '../../../api/client';
import { DeployForm } from './DeployForm';

vi.mock('../../../hooks/useProjectRole', async (original) => (await import('../../../test/projectRole')).asOwner(original));

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const fn = { id: 'hello', projectId: 'p1', name: 'Hello', files: [{ path: 'index.ts', content: 'a' }], active: true, version: 2, createdAt: '', updatedAt: '' };

function mount(editing: typeof fn | null, onNew = vi.fn()) {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter><DeployForm projectId="p1" editing={editing} onNew={onNew} onDone={() => undefined} onOpen={() => undefined} /></MemoryRouter>
    </QueryClientProvider>,
  );
  return onNew;
}

describe('DeployForm', () => {
  test('a redeploy keeps its id fixed, says so in the title and button, and can start a new function', async () => {
    const onNew = mount(fn);
    expect(screen.getByRole('heading', { name: 'Redeploy Hello' })).toBeInTheDocument();
    expect(screen.getByLabelText('ID (slug)')).toHaveAttribute('readonly');
    expect(screen.getByRole('button', { name: 'Redeploy' })).toBeEnabled();
    await userEvent.click(screen.getByRole('button', { name: 'Start a new function' }));
    expect(onNew).toHaveBeenCalledOnce();
  });

  test('a new function with an empty display name says what is missing and the button stays off', async () => {
    mount(null);
    await userEvent.type(screen.getByLabelText('ID (slug)'), 'a');
    const button = screen.getByRole('button', { name: 'Deploy' });
    expect(button).toBeDisabled();
    expect(screen.getByText('Give it a display name.')).toBeInTheDocument();
    expect(button).toHaveAccessibleDescription('Give it a display name.');
    await userEvent.type(screen.getByLabelText('Display name'), 'A');
    expect(button).toBeEnabled();
    expect(screen.queryByText('Give it a display name.')).toBeNull();
    expect(button).not.toHaveAttribute('aria-describedby');
  });

  test('a new function cannot be deployed until it has an id and a name', async () => {
    mount(null);
    expect(screen.getByRole('button', { name: 'Deploy' })).toBeDisabled();
    await userEvent.type(screen.getByLabelText('ID (slug)'), 'a');
    expect(screen.getByRole('button', { name: 'Deploy' })).toBeDisabled();
    await userEvent.type(screen.getByLabelText('Display name'), 'A');
    expect(screen.getByRole('button', { name: 'Deploy' })).toBeEnabled();
    expect(api.post).not.toHaveBeenCalled();
  });
});
