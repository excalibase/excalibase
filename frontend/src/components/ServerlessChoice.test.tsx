import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { ServerlessChoice } from './ServerlessChoice';

describe('ServerlessChoice', () => {
  test('marks the current mode and reports a change', async () => {
    const onChange = vi.fn();
    render(<ServerlessChoice value={false} onChange={onChange} />);
    expect(screen.getByTestId('provision-serverless-off')).toBeChecked();
    expect(screen.getByTestId('provision-serverless-on')).not.toBeChecked();
    await userEvent.setup().click(screen.getByTestId('provision-serverless-on'));
    expect(onChange).toHaveBeenCalledWith(true);
    expect(screen.getByText(/price is the same/)).toBeInTheDocument();
  });
});
