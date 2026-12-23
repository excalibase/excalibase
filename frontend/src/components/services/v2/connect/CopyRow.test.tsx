import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { CopyRow } from './CopyRow';

const ADDRESS = 'https://api.example.test/projects/p1/graphql';

describe('CopyRow', () => {
  test('on a phone the address wraps under its label, so all of it can be read', () => {
    render(<CopyRow label="GraphQL" value={ADDRESS} />);
    expect(screen.getByText(ADDRESS)).toHaveClass('max-md:whitespace-normal', 'max-md:break-all');
    expect(screen.getByText('GraphQL')).toHaveClass('max-md:w-full');
    expect(screen.getByText(ADDRESS).parentElement).toHaveClass('max-md:flex-wrap');
  });

  test('copy still copies the whole address', async () => {
    const user = userEvent.setup();
    const write = vi.spyOn(navigator.clipboard, 'writeText').mockResolvedValue();
    render(<CopyRow label="REST" value={ADDRESS} />);
    await user.click(screen.getByRole('button', { name: 'Copy REST' }));
    expect(write).toHaveBeenCalledWith(ADDRESS);
    expect(screen.getByRole('button', { name: 'Copy REST' })).toHaveTextContent('Copied');
  });
});
