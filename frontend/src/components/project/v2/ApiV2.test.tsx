import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen } from '@testing-library/react';
import { ApiV2 } from './ApiV2';
import { renderTab, resetPlane } from '../../services/v2/dbTabTestKit';

vi.mock('../../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

beforeEach(() => resetPlane());

describe('API page', () => {
  test('one h1, what the API is, the snippets and where the keys are', async () => {
    renderTab(<ApiV2 />, '/project/p1');
    expect(await screen.findByRole('heading', { level: 1, name: 'API' })).toBeInTheDocument();
    expect(screen.getByText(/GraphQL and REST are generated from your database schema/)).toBeInTheDocument();
    expect(await screen.findByTestId('connect-unavailable')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'API keys' })).toHaveAttribute('href', '/project/p1/api-keys');
  });
});
