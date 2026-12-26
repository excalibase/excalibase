import { describe, test, expect, beforeEach, vi } from 'vitest';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { MemoryRouter, Route, Routes } from 'react-router-dom';
import { SettingsPage } from './SettingsPage';
import { api } from '../api/client';

vi.mock('../hooks/useProjectRole', async (original) => (await import('../test/projectRole')).asOwner(original));

vi.mock('../api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn() } }));

const MYSQL_PROJECT = {
  projectId: 'p-my', orgId: 'o', databaseType: 'MYSQL', mysqlVersion: '8.4.9', tier: 'FREE', status: 'ACTIVE',
  host: 'moco-p-my-mysql-primary.o-p-my.svc.cluster.local', port: 3306, databaseName: 'app', namespace: 'o-p-my',
  deletionProtection: true,
};

const MYSQL_CREDENTIALS = {
  projectId: 'p-my', host: MYSQL_PROJECT.host, port: 3306, databaseName: 'app', username: 'admin',
  sslMode: 'VERIFY_IDENTITY', engine: 'mysql',
  connectionUrl: `mysql://admin:<password>@${MYSQL_PROJECT.host}:3306/app?ssl-mode=VERIFY_IDENTITY`,
  jdbcUrl: `jdbc:mysql://${MYSQL_PROJECT.host}:3306/app?sslMode=VERIFY_IDENTITY`,
};

// EXC-585: published on its own port, TLS always required; EXC-589: the project CA verifies it.
const MYSQL_ENDPOINT = {
  projectId: 'p-my', publicOffered: true, publicEnabled: true, available: true, canChange: true,
  host: 'p-my.db.example.com', port: 32010, requireTls: true, engine: 'mysql', database: 'app', username: 'admin',
  connectionStrings: { requireTls: 'mysql://admin@p-my.db.example.com:32010/app?ssl-mode=VERIFY_IDENTITY', allowPlaintext: '' },
  caCertificate: '-----BEGIN CERTIFICATE-----\nMYSQLCA\n-----END CERTIFICATE-----\n',
};

function renderSettings() {
  vi.mocked(api.get).mockImplementation((url: string) => {
    if (url === '/provision/p-my') return Promise.resolve({ data: MYSQL_PROJECT } as never);
    if (url === '/provision/p-my/credentials') return Promise.resolve({ data: MYSQL_CREDENTIALS } as never);
    if (url === '/projects/p-my/db-endpoint') return Promise.resolve({ data: MYSQL_ENDPOINT } as never);
    return Promise.reject(new Error(`unexpected GET ${url}`));
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={['/project/p-my/settings']}>
        <Routes>
          <Route path="/project/:projectId/settings" element={<SettingsPage />} />
        </Routes>
      </MemoryRouter>
    </QueryClientProvider>,
  );
}

// ADR 0041: a MySQL project's settings keep its lifecycle (pause, resume,
// minor upgrade, delete) and drop the Postgres-only cards.
describe('SettingsPage — MySQL', () => {
  beforeEach(() => vi.clearAllMocks());

  test('keeps the lifecycle and the MySQL version, drops the Postgres cards', async () => {
    renderSettings();
    expect(await screen.findByTestId('lifecycle-section')).toBeInTheDocument();
    expect(screen.getByTestId('minor-upgrade-card')).toHaveTextContent('MySQL 8.4.9');
    expect(screen.getByTestId('minor-upgrade-btn')).toBeEnabled();
    expect(screen.getAllByText('MySQL Version').length).toBeGreaterThan(0);
    expect(screen.queryByText('PostgreSQL Version')).not.toBeInTheDocument();
    // EXC-586: backups are read-only here, as for Postgres; Backups is where they are used.
    expect(screen.getByTestId('backup-config-card')).toBeInTheDocument();
    for (const id of ['connect-section', 'cluster-settings-card']) {
      expect(screen.queryByTestId(id)).not.toBeInTheDocument();
    }
    for (const url of ['/provision/p-my/cluster']) {
      expect(api.get).not.toHaveBeenCalledWith(url);
    }
  });

  test('the danger zone says the kept backup leaves out the app users', async () => {
    renderSettings();
    expect(await screen.findByTestId('deletion-grace-note')).toHaveTextContent(
      "The kept backup does not hold your app's users and sign-in data. They are deleted for good.",
    );
  });

  // EXC-584: the owner's login, as MySQL clients take it, TLS required.
  test('shows the MySQL login and its connection strings with a password placeholder, no internal host', async () => {
    renderSettings();
    expect(await screen.findByTestId('conn-mysql-section')).toBeInTheDocument();
    expect(screen.getByTestId('conn-username')).toHaveTextContent('admin');
    expect(await screen.findByTestId('conn-mysql-public')).toHaveTextContent(
      'mysql://admin:<password>@p-my.db.example.com:32010/app?ssl-mode=VERIFY_IDENTITY&ssl-ca=p-my-ca.crt',
    );
    expect(screen.queryByTestId('conn-mysql-internal')).not.toBeInTheDocument();
    expect(screen.getByTestId('conn-mysql-jdbc')).toHaveTextContent(
      'jdbc:mysql://p-my.db.example.com:32010/app?sslMode=VERIFY_IDENTITY',
    );
    expect(screen.getByTestId('conn-mysql-section')).toHaveTextContent('TLS required');
    expect(screen.queryByTestId('conn-postgres-section')).not.toBeInTheDocument();
    expect(screen.queryByText(/postgresql:\/\//)).not.toBeInTheDocument();
    expect(document.body.textContent).not.toContain('svc.cluster.local');
  });

  test('offers the public port, its verifying MySQL string and the project CA', async () => {
    renderSettings();
    expect(await screen.findByTestId('public-port-card')).toBeInTheDocument();
    expect(await screen.findByTestId('conn-mysql-public')).toHaveTextContent(
      'mysql://admin:<password>@p-my.db.example.com:32010/app?ssl-mode=VERIFY_IDENTITY&ssl-ca=p-my-ca.crt',
    );
    expect(screen.getByTestId('conn-ca-download')).toHaveAttribute('download', 'p-my-ca.crt');
  });
});
