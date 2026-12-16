import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { TabStrip } from './TabStrip';

const TABS = [{ key: 'users', label: 'Users' }, { key: 'accounts', label: 'Service accounts' }, { key: 'policies', label: 'Policies' }];

describe('TabStrip', () => {
  test('marks only the active tab selected and leaves the others out of the tab order', () => {
    render(<TabStrip label="Access sections" tabs={TABS} active="accounts" onSelect={() => {}} />);
    expect(screen.getByRole('tablist', { name: 'Access sections' })).toBeInTheDocument();
    expect(screen.getByRole('tab', { name: 'Service accounts' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('tab', { name: 'Service accounts' })).toHaveAttribute('tabindex', '0');
    expect(screen.getByRole('tab', { name: 'Users' })).toHaveAttribute('aria-selected', 'false');
    expect(screen.getByRole('tab', { name: 'Users' })).toHaveAttribute('tabindex', '-1');
  });

  test('a click selects and the arrow keys move with wrap-around', async () => {
    const onSelect = vi.fn();
    render(<TabStrip label="Access sections" tabs={TABS} active="users" onSelect={onSelect} />);
    await userEvent.click(screen.getByRole('tab', { name: 'Policies' }));
    expect(onSelect).toHaveBeenLastCalledWith('policies');
    screen.getByRole('tab', { name: 'Users' }).focus();
    await userEvent.keyboard('{ArrowLeft}');
    expect(onSelect).toHaveBeenLastCalledWith('policies');
    await userEvent.keyboard('{End}');
    expect(onSelect).toHaveBeenLastCalledWith('policies');
    await userEvent.keyboard('{Home}');
    expect(onSelect).toHaveBeenLastCalledWith('users');
  });
});
