import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen, waitFor } from '@testing-library/react';
import { MemoryRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RegisterPage } from './RegisterPage';
import { LoginPage } from './LoginPage';
import { api } from '../api/client';

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn() } }));

const SENTENCE = 'By creating an account you agree to the Terms and the Acceptable Use Policy. Read our privacy policy.';

function serve(deploymentMode: string, providers: string[]) {
  vi.mocked(api.get).mockImplementation(async (url: string) => {
    if (url === '/config') return { data: { deploymentMode } } as never;
    return { data: { providers } } as never;
  });
}

function renderPage(page = <RegisterPage />) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter>{page}</MemoryRouter>
    </QueryClientProvider>,
  );
  return client;
}

const lines = () => screen.queryAllByText((_, el) => el?.tagName === 'P' && el.textContent === SENTENCE);

describe('sign-up terms line', () => {
  beforeEach(() => vi.clearAllMocks());

  test('on the cloud it is under the button, with its links', async () => {
    serve('cloud', []);
    renderPage();
    await waitFor(() => expect(lines()).toHaveLength(1));
    const button = screen.getByRole('button', { name: /create account/i });
    expect(button.compareDocumentPosition(lines()[0]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(screen.getByRole('link', { name: 'Terms' })).toHaveAttribute('href', 'https://excalibase.io/terms/');
    expect(screen.getByRole('link', { name: 'Acceptable Use Policy' })).toHaveAttribute('href', 'https://excalibase.io/acceptable-use/');
    // The privacy policy is something to read, not to agree to: it stands outside that sentence.
    expect(screen.getByRole('link', { name: 'privacy policy' })).toHaveAttribute('href', 'https://excalibase.io/privacy/');
    expect(lines()[0].textContent).not.toMatch(/agree[^.]*privacy/i);
    expect(screen.queryByRole('checkbox')).toBeNull();
  });

  test('it is under the Google and GitHub buttons too', async () => {
    serve('cloud', ['google', 'github']);
    renderPage();
    await screen.findByRole('link', { name: /continue with github/i });
    await waitFor(() => expect(lines()).toHaveLength(2));
    const github = screen.getByRole('link', { name: /continue with github/i });
    expect(github.compareDocumentPosition(lines()[0]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(lines()[0].compareDocumentPosition(screen.getByLabelText('Username')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  test('a self-hosted install shows none', async () => {
    serve('selfhosted', ['github']);
    const client = renderPage();
    await screen.findByRole('link', { name: /continue with github/i });
    await waitFor(() => expect(client.getQueryData(['config'])).toBeDefined());
    expect(lines()).toHaveLength(0);
  });
});

describe('sign-in page terms line', () => {
  beforeEach(() => vi.clearAllMocks());

  test('on the cloud it is under the Google and GitHub buttons, which can create an account', async () => {
    serve('cloud', ['google', 'github']);
    renderPage(<LoginPage />);
    const github = await screen.findByRole('link', { name: /continue with github/i });
    await waitFor(() => expect(lines()).toHaveLength(1));
    expect(github.compareDocumentPosition(lines()[0]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(lines()[0].compareDocumentPosition(screen.getByLabelText('Password')) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
  });

  test('a self-hosted install shows none', async () => {
    serve('selfhosted', ['github']);
    const client = renderPage(<LoginPage />);
    await screen.findByRole('link', { name: /continue with github/i });
    await waitFor(() => expect(client.getQueryData(['config'])).toBeDefined());
    expect(lines()).toHaveLength(0);
  });
});
