import { describe, test, expect, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { ProjectTabs } from './ProjectBar';
import { ProjectPages } from './ProjectPages';
import { useHeldSecret } from '../../../stores/held-secret';

vi.mock('../../../hooks/useProvisioning', () => ({ useInstance: () => ({ data: undefined }) }));
vi.mock('./useProjectPages', () => ({ useProjectPages: () => [{ key: 'k', label: 'Vault', to: '/project/p1/vault' }] }));

const Where = () => <p data-testid="where">{useLocation().pathname}</p>;
const page = (ui: React.ReactNode) => render(
  <MemoryRouter initialEntries={['/project/p1']}>
    <Routes><Route path="/project/:projectId/*" element={<>{ui}<Where /></>} /></Routes>
  </MemoryRouter>,
);

beforeEach(() => { vi.restoreAllMocks(); useHeldSecret.setState({ holders: ['sdk-key-secret'] }); });

describe('a held one-time secret and the project navigation', () => {
  test('the project tabs ask first, and stay when the person says no', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    page(<ProjectTabs />);
    await userEvent.click(screen.getByRole('link', { name: 'Settings' }));
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(screen.getByTestId('where')).toHaveTextContent('/project/p1');
    expect(screen.getByTestId('where')).not.toHaveTextContent('settings');
  });

  test('control: with nothing held the same click goes through without asking', async () => {
    useHeldSecret.setState({ holders: [] });
    const confirm = vi.spyOn(window, 'confirm');
    page(<ProjectTabs />);
    await userEvent.click(screen.getByRole('link', { name: 'Settings' }));
    expect(confirm).not.toHaveBeenCalled();
    expect(screen.getByTestId('where')).toHaveTextContent('/project/p1/settings');
  });

  test('the phone menu links ask first too', async () => {
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    page(<ProjectPages />);
    await userEvent.click(screen.getByRole('link', { name: 'Vault' }));
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(screen.getByTestId('where')).not.toHaveTextContent('vault');
  });
});
