import { describe, expect, test, vi, beforeEach } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { NewOrgForm } from './NewOrgForm';
import { createOrg } from '../../api/orgs';

vi.mock('../../api/orgs', () => ({ createOrg: vi.fn() }));

function mount(onCancel = vi.fn()) {
  render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter initialEntries={['/orgs']}>
        <Routes>
          <Route path="/orgs" element={<NewOrgForm onCancel={onCancel} />} />
          <Route path="/orgs/:id" element={<p>org opened</p>} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
  return onCancel;
}

describe('NewOrgForm', () => {
  beforeEach(() => { vi.mocked(createOrg).mockReset(); });

  test('the slug follows the name until it is typed by hand', async () => {
    mount();
    await userEvent.type(screen.getByLabelText('Name'), 'Big Co');
    expect(screen.getByLabelText('Slug')).toHaveValue('big-co');
    await userEvent.clear(screen.getByLabelText('Slug'));
    await userEvent.type(screen.getByLabelText('Slug'), 'mine');
    await userEvent.type(screen.getByLabelText('Name'), ' Two');
    expect(screen.getByLabelText('Slug')).toHaveValue('mine');
  });

  test('creating opens the new organization; a refusal stays on screen and keeps the form', async () => {
    vi.mocked(createOrg).mockRejectedValueOnce({ response: { data: { error: 'slug taken' } } });
    vi.mocked(createOrg).mockResolvedValueOnce({ id: 'o9', name: 'Big Co', slug: 'big-co', tier: 'FREE' } as never);
    mount();
    await userEvent.type(screen.getByLabelText('Name'), 'Big Co');
    await userEvent.click(screen.getByRole('button', { name: 'Create' }));
    expect(await screen.findByRole('alert')).toHaveTextContent('slug taken');
    expect(screen.getByLabelText('Name')).toHaveValue('Big Co');
    await userEvent.click(screen.getByRole('button', { name: 'Create' }));
    expect(await screen.findByText('org opened')).toBeInTheDocument();
  });

  test('Cancel calls back', async () => {
    const cancel = mount();
    await userEvent.click(screen.getByRole('button', { name: 'Cancel' }));
    expect(cancel).toHaveBeenCalledOnce();
  });
});
