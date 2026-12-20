import { describe, test, expect, vi, beforeEach } from 'vitest';
import { screen, within } from '@testing-library/react';
import { HomePage } from './HomePage';
import { creditOverview, mountWith, project } from '../../test/homeFixtures';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), delete: vi.fn() } }));

beforeEach(() => vi.clearAllMocks());
const widget = async () => within(await screen.findByRole('region', { name: 'Credits & usage' }));

describe('Home credits widget', () => {
  test('shows the balance and how long it lasts', async () => {
    mountWith({ projects: [project('p1')], features: { credits: true }, credits: creditOverview() }, <HomePage />);
    const credits = await widget();
    expect(await credits.findByText('$300.00')).toBeInTheDocument();
    expect(credits.getByText('Credit lasts another')).toBeInTheDocument();
    expect(credits.queryByRole('status')).not.toBeInTheDocument();
  });

  test('warns when the credit runs low and when it is used up', async () => {
    mountWith({ projects: [project('p1')], features: { credits: true }, credits: creditOverview({ balanceMicros: 30_000_000 }) }, <HomePage />);
    expect(await (await widget()).findByText('Your credit is running low.')).toBeInTheDocument();
  });

  test('says used up at zero', async () => {
    mountWith({ projects: [project('p1')], features: { credits: true }, credits: creditOverview({ balanceMicros: 0, lots: [] }) }, <HomePage />);
    expect(await (await widget()).findByText('Your credit is used up.')).toBeInTheDocument();
  });

  test('shows no money while the feature is off', async () => {
    mountWith({ projects: [project('p1')], credits: creditOverview() }, <HomePage />);
    const credits = await widget();
    expect(await credits.findByText('Projects')).toBeInTheDocument();
    expect(credits.queryByText('Credit balance')).not.toBeInTheDocument();
  });
});

describe('Home credits widget while the sign-up credit is on its way (EXC-1035 U3)', () => {
  const pending = creditOverview({ balanceMicros: 0, lots: [], entries: [], trial: { state: 'pending', amountMicros: 300_000_000, days: 90 } });

  test('says the credit is being added, and never counts it in the balance', async () => {
    mountWith({ projects: [], features: { credits: true }, credits: pending }, <HomePage />);
    const credits = await widget();
    expect(await credits.findByText('Your $300.00 sign-up credit is being added. It is not in the balance yet.')).toBeInTheDocument();
    expect(credits.getByText('Credit balance').nextSibling).toHaveTextContent('$0.00');
  });

  test('says nothing of the kind once it has been granted', async () => {
    mountWith({ projects: [project('p1')], features: { credits: true }, credits: creditOverview() }, <HomePage />);
    const credits = await widget();
    expect(await credits.findByText('$300.00')).toBeInTheDocument();
    expect(credits.queryByText(/being added/)).not.toBeInTheDocument();
  });
});
