import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ErrorState } from './ErrorState';

describe('ErrorState', () => {
  test('says what happened and offers Try again, which calls back', async () => {
    const retry = vi.fn();
    render(<ErrorState title="Could not load the project" onRetry={retry}>Your data is safe.</ErrorState>);
    expect(screen.getByRole('alert')).toHaveTextContent('Could not load the project');
    expect(screen.getByText('Your data is safe.')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(retry).toHaveBeenCalledOnce();
  });

  test('without a retry there is no button', () => {
    render(<ErrorState title="Nope" />);
    expect(screen.queryByRole('button')).not.toBeInTheDocument();
  });
});
