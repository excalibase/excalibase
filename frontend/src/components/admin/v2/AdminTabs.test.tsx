import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { AdminTabs } from './AdminTabs';

const tabs = [{ id: 'a', label: 'A' }, { id: 'b', label: 'B' }, { id: 'c', label: 'C', startsGroup: true }];

describe('AdminTabs', () => {
  test('is a column on a wide screen and one row that scrolls sideways, never wrapping, on a narrow one', () => {
    render(<AdminTabs tabs={tabs} active="a" onChange={() => {}} />);
    const list = screen.getByRole('tablist');
    expect(list).toHaveAttribute('aria-orientation', 'vertical');
    expect(list).toHaveClass('flex-row', 'flex-nowrap', 'overflow-x-auto', 'md:flex-col');
    expect(list).not.toHaveClass('flex-wrap');
    for (const tab of screen.getAllByRole('tab')) expect(tab).toHaveClass('whitespace-nowrap', 'shrink-0');
  });

  test('the chosen section is marked, and a count sits after its name', () => {
    render(<AdminTabs tabs={[{ id: 'a', label: 'A', badge: { text: '3', tone: 'warn' } }, { id: 'b', label: 'B' }]} active="a" onChange={() => {}} />);
    expect(screen.getByRole('tab', { name: 'A · 3' })).toHaveAttribute('aria-selected', 'true');
    expect(screen.getByRole('tab', { name: 'B' })).toHaveAttribute('aria-selected', 'false');
  });

  test('draws a separator only before a tab that starts a group', () => {
    render(<AdminTabs tabs={tabs} active="a" onChange={() => {}} />);
    const separators = screen.getByRole('tablist').querySelectorAll('[data-tab-separator]');
    expect(separators).toHaveLength(1);
    expect(separators[0].nextElementSibling).toBe(screen.getByRole('tab', { name: 'C' }));
    expect(separators[0]).toHaveAttribute('aria-hidden', 'true');
    expect(separators[0]).not.toHaveAttribute('role');
  });

  test('brings the active tab into view when it changes', () => {
    const scroll = vi.fn();
    Element.prototype.scrollIntoView = scroll;
    const { rerender } = render(<AdminTabs tabs={tabs} active="a" onChange={() => {}} />);
    scroll.mockClear();
    rerender(<AdminTabs tabs={tabs} active="c" onChange={() => {}} />);
    expect(scroll).toHaveBeenCalledTimes(1);
    expect(scroll.mock.contexts[0]).toBe(screen.getByRole('tab', { name: 'C' }));
  });

  test('on a narrow screen, where the list is a row, Left and Right move too; Up and Down still do', async () => {
    const change = vi.fn();
    render(<AdminTabs tabs={tabs} active="a" onChange={change} />);
    screen.getByRole('tab', { name: 'A' }).focus();
    await userEvent.keyboard('{ArrowRight}');
    expect(change).toHaveBeenLastCalledWith('b');
    expect(screen.getByRole('tab', { name: 'B' })).toHaveFocus();
    await userEvent.keyboard('{ArrowLeft}');
    expect(change).toHaveBeenLastCalledWith('a');
    await userEvent.keyboard('{ArrowDown}');
    expect(change).toHaveBeenLastCalledWith('b');
  });
});
