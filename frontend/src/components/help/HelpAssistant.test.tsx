import { beforeEach, describe, expect, test, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter } from 'react-router-dom';
import { TopBar } from '../layout/v2/TopBar';
import { HelpAssistant } from './HelpAssistant';
import { useSupportEmail } from '../../hooks/useDeploymentMode';
import { api } from '../../api/client';
import { useAuthStore } from '../../stores/auth-store';

vi.mock('../../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const OPEN = 'Ask the help assistant';
const QUESTION = 'How do I restore a backup?';
const DOC = 'https://excalibase.io/docs/provisioning/backup-restore/';

// Appears once /api/config has answered, so an absence check never passes early.
function Loaded() {
  return useSupportEmail() ? <p>config loaded</p> : null;
}

function renderBar(helpBot: boolean | undefined, customerPages = true) {
  useAuthStore.setState({ user: { id: 'u1', username: 'dev', email: 'dev@example.test', role: 'user' }, isAuthenticated: true });
  vi.mocked(api.get).mockResolvedValue({ data: { deploymentMode: 'cloud', supportEmail: 'help@example.test', helpBot } } as never);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <Loaded />
        <TopBar onSearch={customerPages ? () => {} : undefined} />
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

async function openPanel() {
  await userEvent.click(await screen.findByRole('button', { name: OPEN }));
}

async function ask(question: string) {
  await userEvent.type(screen.getByLabelText('Your question'), question);
  await userEvent.click(screen.getByRole('button', { name: 'Ask' }));
}

const refusal = (status: number, data: unknown) => Object.assign(new Error('refused'), { isAxiosError: true, response: { status, data } });

describe('help assistant', () => {
  beforeEach(() => {
    vi.mocked(api.get).mockReset();
    vi.mocked(api.post).mockReset();
  });

  test.each([
    ['the server says it is off', false, true],
    ['an older server says nothing', undefined, true],
    ['on the admin host', true, false],
  ])('is not offered when %s', async (_name, helpBot, customerPages) => {
    renderBar(helpBot, customerPages);
    await screen.findByText('config loaded');
    expect(screen.queryByRole('button', { name: OPEN })).not.toBeInTheDocument();
  });

  test('says before anything is sent that it is an AI and where the question goes', async () => {
    renderBar(true);
    await openPanel();
    const notice = screen.getByRole('note');
    expect(notice).toHaveTextContent('AI, not a person');
    expect(notice).toHaveTextContent('sent to an AI provider');
    expect(notice).toHaveTextContent('can be wrong');
    expect(api.post).not.toHaveBeenCalled();
  });

  test('shows the answer as plain text with links to the docs pages', async () => {
    vi.mocked(api.post).mockResolvedValue({
      data: { answered: true, answer: '<b>Open</b> the backups page.', sources: [{ title: 'Backup and restore', url: DOC }, { title: 'Elsewhere', url: 'https://evil.example/x' }] },
    } as never);
    renderBar(true);
    await openPanel();
    await ask(QUESTION);
    expect(await screen.findByText('<b>Open</b> the backups page.')).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Backup and restore' })).toHaveAttribute('href', DOC);
    expect(screen.queryByRole('link', { name: 'Elsewhere' })).not.toBeInTheDocument();
    expect(api.post).toHaveBeenCalledWith('/help/ask', { question: QUESTION });
    expect(screen.getByLabelText('Your question')).toHaveValue('');
  });

  test('says so when the docs do not answer', async () => {
    vi.mocked(api.post).mockResolvedValue({ data: { answered: false, answer: '', sources: [] } } as never);
    renderBar(true);
    await openPanel();
    await ask(QUESTION);
    expect(await screen.findByText(/I don't know/)).toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Browse the docs' })).toBeInTheDocument();
  });

  test.each([
    [429, 'you have reached today\'s question limit; try again tomorrow'],
    [503, 'the help assistant is not available now'],
  ])('shows the server\'s own words for a %i and keeps the question', async (status, message) => {
    vi.mocked(api.post).mockRejectedValue(refusal(status, `${message}\n`));
    renderBar(true);
    await openPanel();
    await ask(QUESTION);
    expect(await screen.findByRole('alert')).toHaveTextContent(message);
    expect(screen.getByLabelText('Your question')).toHaveValue(QUESTION);
    expect(screen.getByRole('link', { name: 'Browse the docs' })).toHaveAttribute('href', 'https://excalibase.io/docs');
  });

  test('sends nothing for an empty question', async () => {
    renderBar(true);
    await openPanel();
    expect(screen.getByRole('button', { name: 'Ask' })).toBeDisabled();
    await ask('   ');
    await waitFor(() => expect(api.post).not.toHaveBeenCalled());
  });

  test('is in the account menu too, where a phone finds it', async () => {
    renderBar(true);
    await screen.findByRole('button', { name: OPEN });
    await userEvent.click(screen.getByRole('button', { name: 'Account menu' }));
    await userEvent.click(screen.getByRole('menuitem', { name: OPEN }));
    expect(screen.getByRole('note')).toBeInTheDocument();
  });

  test('renders nothing until it is opened', () => {
    const client = new QueryClient();
    render(<QueryClientProvider client={client}><HelpAssistant open={false} onClose={() => {}} /></QueryClientProvider>);
    expect(screen.queryByLabelText('Your question')).not.toBeInTheDocument();
  });
});
