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

  test('marks serverless as experimental next to the choice', () => {
    render(<ServerlessChoice value={true} onChange={vi.fn()} />);
    expect(screen.getByTestId('serverless-experimental-badge')).toHaveTextContent('Experimental');
    expect(screen.getByTestId('serverless-experimental-note')).toHaveTextContent(
      'Experimental: a sleeping database takes a few seconds to wake. Available for single-copy Postgres only.',
    );
  });
});
