import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { describe, expect, test, vi } from 'vitest';
import { ServicePanel } from './ServicePanel';

// The file of the app panel never arrives.
vi.mock('./AppPanel', () => new Promise(() => undefined));

describe('ServicePanel', () => {
  test('can be closed while its file is still on the way', async () => {
    const onClose = vi.fn();
    render(<ServicePanel projectId="p1" service={{ kind: 'app', id: 'api' }} tab="deploys" onTab={vi.fn()} onClose={onClose} />);

    await userEvent.click(screen.getByRole('button', { name: 'Close panel' }));

    expect(onClose).toHaveBeenCalledTimes(1);
  });
});
