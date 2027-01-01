import { describe, test, expect, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { StartWith, startCards } from './StartWith';
import { VersionSelect } from './VersionSelect';
import { PlanSummary } from './PlanSummary';
import { NewProjectForm } from './NewProjectForm';
import { engineOf, landingOf } from './startOptions';

vi.mock('../../../api/client', () => ({
  api: {
    get: vi.fn(async (url: string) => ({ data: url === '/postgres/catalog' ? { documentDbRef: 'x', majors: [] } : url === '/orgs' || url === '/tiers' ? [] : {} })),
    post: vi.fn(),
  },
}));

const ALL = { mysql: true, apps: true, sites: true, documentDbReason: null };

describe('start options', () => {
  test('image and site start without a database and land on their Add dialog; the engines map to themselves', () => {
    expect(engineOf('image')).toBe('NONE');
    expect(engineOf('site')).toBe('NONE');
    expect(engineOf('mysql')).toBe('MYSQL');
    expect(landingOf('image')('p1')).toBe('/project/p1/containers/new');
    expect(landingOf('site')('p1')).toBe('/project/p1/sites/new');
    expect(landingOf('postgres')('p1')).toBe('/project/p1');
  });

  test('cards the install lacks are left out, and a closed DocumentDB says why and cannot be picked', async () => {
    expect(startCards({ ...ALL, mysql: false, apps: false, sites: false, documentDbReason: null }).map((c) => c.start)).toEqual(['empty', 'postgres', 'documentdb']);
    const onChange = vi.fn();
    render(<StartWith cards={startCards({ ...ALL, documentDbReason: 'Not on this platform.' })} value="empty" onChange={onChange} extra={() => null} />);
    expect(screen.getByRole('radio', { name: 'DocumentDB' })).toBeDisabled();
    expect(screen.getByText('Not on this platform.')).toBeInTheDocument();
    await userEvent.click(screen.getByRole('radio', { name: 'Postgres' }));
    expect(onChange).toHaveBeenCalledWith('postgres');
  });
});

describe('VersionSelect', () => {
  const base = { label: 'Postgres version', versions: [{ value: '15' }, { value: '16', label: '16 · Not published yet', disabled: true }], value: '', onChange: vi.fn(), isLoading: false, error: undefined, testId: 'e' };

  test('lists the versions after a placeholder and reports the pick', async () => {
    const onChange = vi.fn();
    render(<VersionSelect {...base} onChange={onChange} placeholder="Choose a version" />);
    await userEvent.selectOptions(screen.getByLabelText('Postgres version'), '15');
    expect(onChange).toHaveBeenCalledWith('15');
    expect(screen.getByRole('option', { name: '16 · Not published yet' })).toBeDisabled();
  });

  test('says so while loading, and offers nothing when the list failed', () => {
    const { rerender } = render(<VersionSelect {...base} isLoading />);
    expect(screen.getByText(/Loading supported versions/)).toBeInTheDocument();
    rerender(<VersionSelect {...base} error={new Error('x')} />);
    expect(screen.getByTestId('e')).toHaveTextContent('could not be loaded');
    expect(screen.queryByLabelText('Postgres version')).not.toBeInTheDocument();
  });
});

describe('PlanSummary', () => {
  const orgs = [{ id: 'o1', name: 'Acme', slug: 'a', tier: 'FREE', ownerId: 'u' }, { id: 'o2', name: 'Beta', slug: 'b', tier: 'STANDARD', ownerId: 'u' }];

  test('with several organizations the summary lets the person pick one', async () => {
    const onOrgChange = vi.fn();
    const client = new QueryClient();
    render(<QueryClientProvider client={client}><MemoryRouter>
      <PlanSummary orgs={orgs} org={orgs[0]} onOrgChange={onOrgChange} plan={{ tier: 'FREE', cpu: '0.5', memory: '512Mi', storageSize: '5Gi', instances: 1, backupEnabled: true } as never} mysql={false} />
    </MemoryRouter></QueryClientProvider>);
    await userEvent.selectOptions(screen.getByLabelText('Organization'), 'o2');
    expect(onOrgChange).toHaveBeenCalledWith('o2');
    expect(screen.getByText('0.5 vCPU · 512Mi · 5Gi storage')).toBeInTheDocument();
  });
});

describe('NewProjectForm', () => {
  test('renders the form shell', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(<QueryClientProvider client={client}><MemoryRouter><NewProjectForm /></MemoryRouter></QueryClientProvider>);
    expect(await screen.findByRole('heading', { level: 1, name: 'New project' })).toBeInTheDocument();
  });
});

describe('the MySQL card says what MySQL has (EXC-1215)', () => {
  test('REST and GraphQL, and what is not there yet', () => {
    const card = startCards({ mysql: true, apps: false, sites: false, documentDbReason: null }).find((c) => c.start === 'mysql');
    expect(card?.text).toContain('a GraphQL and REST API');
    expect(card?.text).toContain('Realtime and scheduled functions are not available for MySQL yet');
    expect(card?.text).not.toContain('APIs are not available');
  });
});

describe('the image card is marked Alpha', () => {
  test('with the sentence, and no other card but MySQL has one', () => {
    const cards = startCards({ mysql: true, apps: true, sites: true, documentDbReason: null });
    expect(cards.find((c) => c.start === 'image')?.mark).toEqual({ stage: 'alpha', note: 'Apps are in alpha, an early stage: things can change or stop working for a while, so do not run anything important on them yet.' });
    expect(cards.filter((c) => c.mark).map((c) => [c.start, c.mark?.stage])).toEqual([['mysql', 'alpha'], ['image', 'alpha']]);
  });
});
