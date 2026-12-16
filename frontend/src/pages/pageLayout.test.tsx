import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { PAGE_CONTAINER_CLASS, PAGE_TITLE_CLASS } from '../components/ui/v2/pageStyles';
import { ProjectServicesPage } from './ProjectServicesPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));

const TITLED = [
  'components/ui/v2/PageParts.tsx', 'components/ui/v2/PageTitleRow.tsx', 'components/ui/v2/PageTitle.tsx',
  'pages/SdkKeysPage.tsx', 'pages/ProjectVariablesPage.tsx', 'pages/ProjectServicesPage.tsx',
  'pages/home/HomePage.tsx', 'pages/home/ProjectsPage.tsx', 'components/sql/v2/SqlEditorV2.tsx', 'components/schema/v2/SchemaV2.tsx',
  'components/shared/DatabaseOverviewHeader.tsx',
];
// The services page is the canvas: it runs edge to edge, so it is not held by the container.
const CONTAINED = ['pages/UsagePage.tsx', 'components/accesskeys/v2/AccessKeysV2.tsx', 'pages/SdkKeysPage.tsx', 'pages/ProjectVariablesPage.tsx', 'pages/home/HomePage.tsx', 'pages/home/ProjectsPage.tsx'];
const read = (file: string) => readFileSync(resolve(__dirname, '..', file), 'utf8');

describe('one type scale for page titles', () => {
  test.each(TITLED)('%s: every page title uses the shared style', (file) => {
    const titles = [...read(file).matchAll(/<(?:h1|Heading)\b[^>]*>/g)].map((m) => m[0]);
    expect(titles.length).toBeGreaterThan(0);
    for (const title of titles) expect(title, title).toContain('PAGE_TITLE_CLASS');
  });

  test('the shared title is larger than the section headings and semibold', () => {
    expect(PAGE_TITLE_CLASS).toMatch(/text-2xl/);
    expect(PAGE_TITLE_CLASS).toMatch(/font-semibold/);
  });
});

describe('one page container', () => {
  test.each(CONTAINED)('%s: the page is held by the shared max-width container', (file) => {
    expect(read(file)).toContain('PAGE_CONTAINER_CLASS');
  });

  test('the container is centred, width-limited and spaces its sections', () => {
    expect(PAGE_CONTAINER_CLASS).toMatch(/mx-auto/);
    expect(PAGE_CONTAINER_CLASS).toMatch(/max-w-6xl/);
    expect(PAGE_CONTAINER_CLASS).toMatch(/space-y-6/);
  });
});

describe('services page with nothing open', () => {
  test('the services canvas fills the page and the project name is the h1', async () => {
    vi.mocked(api.get).mockImplementation((async (url: string) => {
      if (url === '/config') return { data: { deploymentMode: 'cloud', features: { studio_v2: true } } };
      if (url === '/provision/p1') return { data: { projectId: 'p1', projectName: 'Shop', orgId: 'o', databaseType: 'POSTGRESQL', tier: 'FREE', status: 'ACTIVE', currentStage: 'COMPLETED' } };
      if (url === '/orgs') return { data: [{ id: 'o', name: 'Acme', role: 'owner' }] };
      return { data: [] };
    }) as never);
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MemoryRouter initialEntries={['/project/p1']}>
          <Routes><Route path="/project/:projectId" element={<ProjectServicesPage />} /></Routes>
        </MemoryRouter>
      </QueryClientProvider>,
    );
    expect(await screen.findByRole('heading', { level: 1, name: 'Shop' })).toBeInTheDocument();
    expect(screen.getByTestId('project-services').className).not.toContain('max-w-6xl');
    expect(await screen.findByRole('region', { name: 'Services canvas' })).toBeInTheDocument();
  });
});
