import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen } from '@testing-library/react';
import { Route, Routes } from 'react-router-dom';
import { DashboardPage } from './DashboardPage';
import { mountWith, project } from '../test/homeFixtures';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

const routes = (
  <Routes>
    <Route path="/" element={<DashboardPage />} />
    <Route path="/admin" element={<div>operator console</div>} />
  </Routes>
);

beforeEach(() => {
  vi.clearAllMocks();
  localStorage.clear();
});

describe('DashboardPage', () => {
  test('shows Home', async () => {
    mountWith({ projects: [project('p1')] }, routes);
    expect(await screen.findByTestId('home-page')).toBeInTheDocument();
  });

  test('on the admin host the root still goes to the console ', async () => {
    mountWith({ projects: [], config: { adminHost: globalThis.location.hostname } }, routes);
    expect(await screen.findByText('operator console')).toBeInTheDocument();
    expect(screen.queryByTestId('home-page')).not.toBeInTheDocument();
  });
});
