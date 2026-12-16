import { describe, expect, test, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { ContainersHeader, Spinner, ToneBadge, primaryButton, secondaryButton } from './ContainerBits';
import { SitesHeader } from '../sites/SiteBits';

vi.mock('../../hooks/useDeploymentMode', () => ({ useAppHostingEnabled: () => ({ enabled: true, isLoading: false }), useSitesEnabled: () => ({ enabled: true, isLoading: false }) }));

describe('container page building blocks follow the Design system', () => {
  test('the header is the page h1 with its one-line description and its actions', () => {
    render(<ContainersHeader title="Containers" subtitle="Run your own image." actions={<button type="button">New</button>} />);
    expect(screen.getByRole('heading', { level: 1, name: 'Containers' })).toBeInTheDocument();
    expect(screen.getByText('Run your own image.')).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'New' })).toBeInTheDocument();
  });

  test('the sites header is the same h1', () => {
    render(<MemoryRouter><SitesHeader title="Sites" subtitle="From a CDN." /></MemoryRouter>);
    expect(screen.getByRole('heading', { level: 1, name: 'Sites' })).toBeInTheDocument();
  });

  test('a badge takes its colours from the board tokens, never raw palette colours', () => {
    render(<><ToneBadge label="Running" tone="success" /><ToneBadge label="Failed" tone="error" /><ToneBadge label="Restarts" tone="warning" /></>);
    expect(screen.getByText('Running').className).toMatch(/text-ok-text/);
    expect(screen.getByText('Failed').className).toMatch(/text-bad-text/);
    expect(screen.getByText('Restarts').className).toMatch(/text-warn-text/);
    for (const el of ['Running', 'Failed', 'Restarts']) expect(screen.getByText(el).className).not.toMatch(/(green|red|amber|blue)-\d/);
  });

  test('the loading line is a status the page announces', () => {
    render(<Spinner />);
    expect(screen.getByRole('status', { name: 'Loading' })).toBeInTheDocument();
  });

  test('the shared button classes are the board controls', () => {
    expect(primaryButton.split(' ')).toContain('pri');
    expect(secondaryButton.split(' ')).toContain('btn');
    expect(primaryButton).not.toMatch(/purple-\d/);
  });
});
