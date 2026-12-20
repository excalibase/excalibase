import { describe, test, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { TryIt } from './TryIt';

const props = { apiUrl: 'https://api.example.test', projectId: 'p1', keyReady: true, called: false };

describe('TryIt tabs', () => {
  test('each tab controls a tabpanel that the tab labels', () => {
    render(<TryIt {...props} />);
    const tab = screen.getByRole('tab', { name: 'JavaScript', selected: true });
    const panel = screen.getByRole('tabpanel');
    expect(tab).toHaveAttribute('aria-controls', panel.id);
    expect(panel).toHaveAttribute('aria-labelledby', tab.id);
  });
  test('arrow keys move between tabs, Home and End jump, and only the selected tab is in the Tab order', async () => {
    const user = userEvent.setup();
    render(<TryIt {...props} />);
    screen.getByRole('tab', { name: 'JavaScript' }).focus();
    await user.keyboard('{ArrowRight}');
    expect(screen.getByRole('tab', { name: 'curl', selected: true })).toHaveFocus();
    expect(screen.getByRole('tab', { name: 'JavaScript' })).toHaveAttribute('tabindex', '-1');
    await user.keyboard('{End}');
    expect(screen.getByRole('tab', { name: 'GraphQL', selected: true })).toHaveFocus();
    await user.keyboard('{ArrowRight}');
    expect(screen.getByRole('tab', { name: 'JavaScript', selected: true })).toHaveFocus();
    await user.keyboard('{ArrowLeft}');
    expect(screen.getByRole('tab', { name: 'GraphQL', selected: true })).toHaveFocus();
    await user.keyboard('{Home}');
    expect(screen.getByRole('tab', { name: 'JavaScript', selected: true })).toHaveFocus();
  });
});

describe('TryIt GraphQL example (EXC-1035 U11)', () => {
  test('asks for the table with the columns it is given', async () => {
    const user = userEvent.setup();
    render(<TryIt apiUrl="https://api.example.test" projectId="p1" table="notes" columns={['id', 'body']} keyReady called={false} />);
    for (const tab of ['GraphQL', 'curl']) {
      await user.click(screen.getByRole('tab', { name: tab }));
      expect(screen.getByTestId('try-code').textContent).toContain('{ publicNotes { id body } }');
    }
  });
});

