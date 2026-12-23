import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, waitFor, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { AiToolsV2 } from './AiToolsV2';
import { api } from '../../../api/client';
import { useHeldSecret } from '../../../stores/held-secret';
import { plane, renderTab, resetPlane } from '../../services/v2/dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const TOKEN = 'excb_SECRETTOKENVALUE0123456789';

beforeEach(() => {
  resetPlane();
  useHeldSecret.setState({ holders: [] });
  plane.routes['/projects/p1/ai-activity*'] = { calls: [] };
});

const create = async () => {
  renderTab(<AiToolsV2 />, '/project/p1');
  await userEvent.click(await screen.findByRole('button', { name: 'Create token and show setup' }));
};

describe('Connect your AI tool', () => {
  test('one h1, tool and access choices, expiry, and the activity feed', async () => {
    renderTab(<AiToolsV2 />, '/project/p1');
    expect(await screen.findByRole('heading', { level: 1, name: 'Connect your AI tool' })).toBeInTheDocument();
    expect(screen.getByRole('radio', { name: 'Cursor' })).toBeChecked();
    expect(screen.getByRole('radio', { name: 'Read only' })).toBeChecked();
    expect(screen.getByLabelText('Token expires')).toHaveValue('90d');
    expect(screen.getByRole('radio', { name: 'Gemini CLI' })).toBeInTheDocument();
  });

  test('creating sends the project, access and expiry, shows the setup once and holds the shell', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { token: TOKEN, name: 'Claude Code MCP' } } as never);
    renderTab(<AiToolsV2 />, '/project/p1');
    await userEvent.click(await screen.findByRole('radio', { name: 'Claude Code' }));
    await userEvent.click(screen.getByRole('radio', { name: 'Read and write' }));
    await userEvent.click(screen.getByRole('button', { name: 'Create token and show setup' }));
    const setup = await screen.findByTestId('mcp-setup');
    expect(api.post).toHaveBeenCalledWith('/auth/tokens', expect.objectContaining({ name: 'Claude Code MCP', scopes: ['read', 'write'], expiresIn: '90d', projectId: 'p1' }));
    expect(setup).toHaveTextContent(TOKEN);
    expect(useHeldSecret.getState().holders).toContain('ai-tool-token');
    await userEvent.keyboard('{Escape}');
    expect(screen.getByTestId('mcp-setup')).toBeInTheDocument();
    await userEvent.click(within(setup).getByRole('button', { name: 'I have saved it' }));
    expect(screen.queryByTestId('mcp-setup')).not.toBeInTheDocument();
    expect(useHeldSecret.getState().holders).toEqual([]);
  });

  test('holds the shell while the token request is in flight', async () => {
    let finish: (v: unknown) => void = () => undefined;
    vi.mocked(api.post).mockReturnValue(new Promise((resolve) => { finish = resolve; }) as never);
    await create();
    await waitFor(() => expect(useHeldSecret.getState().holders).toContain('ai-tool-token'));
    finish({ data: { token: TOKEN, name: 'Cursor MCP' } });
    await screen.findByTestId('mcp-setup');
  });

  test('a refused token says why and holds nothing', async () => {
    vi.mocked(api.post).mockRejectedValue({ response: { data: { error: 'Token limit reached' } } });
    await create();
    expect(await screen.findByRole('alert')).toHaveTextContent('Token limit reached');
    expect(useHeldSecret.getState().holders).toEqual([]);
  });
});

describe('the token is one of the access keys (EXC-1214)', () => {
  const key = (id: string) => ({ id, name: id, accessKeyId: `EXCK${id}`, tokenPrefix: id, scopes: ['read'], createdAt: '2026-12-01T00:00:00Z', expiresAt: '2099-01-01T00:00:00Z' });

  test('says how many are held, and where to free one', async () => {
    plane.routes['/auth/tokens'] = [key('a')];
    renderTab(<AiToolsV2 />, '/project/p1');
    const note = await screen.findByTestId('ai-token-key-note');
    await waitFor(() => expect(note).toHaveTextContent('You hold 1 of 2.'));
    expect(note).toHaveTextContent('Each press makes one of your access keys');
    expect(within(note).getByRole('link', { name: 'Access keys' })).toHaveAttribute('href', '/account/tokens');
  });
});
