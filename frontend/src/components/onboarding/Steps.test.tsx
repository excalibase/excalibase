import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { AccessStep } from './AccessStep';
import { OriginStep, isOrigin } from './OriginStep';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn(), delete: vi.fn() } }));

const wrap = (ui: React.ReactNode) => render(
  <QueryClientProvider client={new QueryClient()}><MemoryRouter>{ui}</MemoryRouter></QueryClientProvider>,
);

describe('isOrigin', () => {
  test.each([
    ['http://localhost:5173', true],
    ['https://shop.example.com', true],
    ['localhost:5173', false],
    ['http://localhost:5173/app', false],
    ['ftp://example.com', false],
    ['', false],
  ])('%s -> %s', (text, ok) => expect(isOrigin(text)).toBe(ok));
});

describe('OriginStep', () => {
  test('a caller who cannot develop gets no input', () => {
    wrap(<OriginStep projectId="p1" canWrite={false} />);
    expect(screen.queryByLabelText('Allowed origin')).not.toBeInTheDocument();
  });
});

describe('AccessStep', () => {
  test('read-only: the choices show but cannot change and there is no save', () => {
    wrap(<AccessStep projectId="p1" table={{ name: 'orders', schema: 'public' }} canWrite={false} />);
    expect(screen.getByRole('checkbox', { name: /Anyone, no sign-in or key needed/ })).toBeDisabled();
    expect(screen.queryByRole('button', { name: 'Save access' })).not.toBeInTheDocument();
  });
});
