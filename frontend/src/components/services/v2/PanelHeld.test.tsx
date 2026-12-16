import { describe, test, expect, vi, beforeEach, afterEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { PanelFrame } from './PanelFrame';
import { useHeldSecret } from '../../../stores/held-secret';

const TABS = [{ key: 'a', label: 'Alpha' }, { key: 'b', label: 'Beta' }];

function setup() {
  const onTab = vi.fn();
  const onClose = vi.fn();
  render(<PanelFrame title="Database" tabs={TABS} tab="a" onTab={onTab} onClose={onClose} idPrefix="x" guardTabs><p>body</p></PanelFrame>);
  return { onTab, onClose };
}

beforeEach(() => useHeldSecret.setState({ holders: [] }));
afterEach(() => vi.restoreAllMocks());

describe('a secret held by a tab of the panel', () => {
  test('control: with nothing held a tab switch and the close button go straight through', async () => {
    const { onTab, onClose } = setup();
    await userEvent.click(screen.getByRole('tab', { name: 'Beta' }));
    expect(onTab).toHaveBeenCalledWith('b');
    await userEvent.click(screen.getByRole('button', { name: 'Close panel' }));
    expect(onClose).toHaveBeenCalled();
  });

  test('switching tab asks first, and a refusal keeps the tab', async () => {
    const { onTab } = setup();
    useHeldSecret.getState().hold('mongo');
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    await userEvent.click(screen.getByRole('tab', { name: 'Beta' }));
    expect(confirm).toHaveBeenCalled();
    expect(onTab).not.toHaveBeenCalled();
    confirm.mockReturnValue(true);
    await userEvent.click(screen.getByRole('tab', { name: 'Beta' }));
    expect(onTab).toHaveBeenCalledWith('b');
  });

  test('the close button and Escape wait while any tab holds a secret', async () => {
    const { onClose } = setup();
    useHeldSecret.getState().hold('mongo');
    expect(await screen.findByRole('button', { name: 'Close panel' })).toBeDisabled();
    screen.getByTestId('service-panel').focus();
    await userEvent.keyboard('{Escape}');
    expect(onClose).not.toHaveBeenCalled();
  });
});

describe('tabs that carry their content over', () => {
  test('without guardTabs a held secret does not make a tab switch ask', async () => {
    const onTab = vi.fn();
    render(<PanelFrame title="Site" tabs={TABS} tab="a" onTab={onTab} onClose={vi.fn()} idPrefix="y"><p>body</p></PanelFrame>);
    useHeldSecret.getState().hold('token');
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    await userEvent.click(screen.getByRole('tab', { name: 'Beta' }));
    expect(confirm).not.toHaveBeenCalled();
    expect(onTab).toHaveBeenCalledWith('b');
  });
});
