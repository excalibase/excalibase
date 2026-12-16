import { afterEach, describe, expect, test, vi } from 'vitest';
import { act, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { MemoryRouter, Route, Routes, useLocation } from 'react-router-dom';
import { useHeldSecret } from '../../../stores/held-secret';
import { GuardedLink } from './GuardedLink';
import { PanelFrame } from './PanelFrame';

const Where = () => <p data-testid="where">{useLocation().pathname}</p>;
const view = () => render(
  <MemoryRouter><Routes><Route path="*" element={<><GuardedLink to="/next">go</GuardedLink><Where /></>} /></Routes></MemoryRouter>,
);

afterEach(() => { act(() => useHeldSecret.setState({ holders: [] })); vi.restoreAllMocks(); });

describe('GuardedLink', () => {
  test('goes straight through when no secret is held (control)', async () => {
    const confirm = vi.spyOn(window, 'confirm');
    view();
    await userEvent.click(screen.getByRole('link', { name: 'go' }));
    expect(confirm).not.toHaveBeenCalled();
    expect(screen.getByTestId('where')).toHaveTextContent('/next');
  });

  test('asks first while a secret is held, and stays put when declined', async () => {
    act(() => useHeldSecret.getState().hold('a'));
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(false);
    view();
    await userEvent.click(screen.getByRole('link', { name: 'go' }));
    expect(confirm).toHaveBeenCalledWith(expect.stringMatching(/shown once/));
    expect(screen.getByTestId('where')).toHaveTextContent('/');
    expect(screen.getByTestId('where')).not.toHaveTextContent('/next');
  });

  test('leaves when the person confirms', async () => {
    act(() => useHeldSecret.getState().hold('a'));
    vi.spyOn(window, 'confirm').mockReturnValue(true);
    view();
    await userEvent.click(screen.getByRole('link', { name: 'go' }));
    expect(screen.getByTestId('where')).toHaveTextContent('/next');
  });
});

describe('PanelFrame registers a held secret', () => {
  test('held while the prop is set, released when it clears or the panel goes away', () => {
    const frame = (held: boolean) => <PanelFrame title="x" onClose={vi.fn()} idPrefix="x" held={held}><p>body</p></PanelFrame>;
    const { rerender, unmount } = render(frame(true));
    expect(useHeldSecret.getState().holders.length).toBe(1);
    rerender(frame(false));
    expect(useHeldSecret.getState().holders.length).toBe(0);
    rerender(frame(true));
    unmount();
    expect(useHeldSecret.getState().holders.length).toBe(0);
  });
});
