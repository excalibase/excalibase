import { afterEach, beforeEach, describe, expect, test, vi } from 'vitest';
import { cleanup, render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { AppsConnectionNote } from './components/AppsConnectionNote';
import { MongoStrings } from './components/ConnectionStrings';
import { DbConnectTab } from './components/services/v2/DbConnectTab';
import { AppVariables } from './components/services/v2/add/AppVariables';
import { VariableForm } from './components/services/v2/app/VariableForm';
import { MongoSecret } from './components/services/v2/more/MongoSecret';
import { database, plane, renderTab, resetPlane, settle } from './components/services/v2/dbTabTestKit';

vi.mock('./api/client', () => ({ api: { get: vi.fn(), post: vi.fn(), put: vi.fn() } }));
vi.mock('./hooks/useProjectRole', async (original) => (await import('./test/projectRole')).asOwner(original));

const sources = import.meta.glob<string>(['./**/*.ts', './**/*.tsx', '!./**/*.test.*'], { query: '?raw', import: 'default', eager: true });
const words = (source: string) => source.replace(/<[^<>]*>/g, ' ').replace(/^\s*\/\/ ?/gm, '').replace(/\s+/g, ' ');
const PROMISES = [
  /DATABASE_URL[^.]{0,40}\b(automatic|inject|by itself)/i,
  /\b(automatic|inject)[^.]{0,40}DATABASE_URL/i,
  /Apps in this project use the DATABASE_URL reference/,
];
const note = () => screen.getByTestId('apps-database-url-note');

beforeEach(() => {
  resetPlane();
  plane.routes['/projects/p1/sdk-keys/'] = { keys: [] };
  plane.routes['/projects/p1/db-endpoint'] = {
    projectId: 'p1', publicOffered: true, publicEnabled: false, available: true, host: 'db.example.test', port: 5432, requireTls: true,
    database: 'shop', username: 'app_user', connectionStrings: { requireTls: '', allowPlaintext: '' }, caCertificate: '', canChange: true,
  };
  plane.routes['/provision/p1/credentials'] = { username: 'app_user', databaseName: 'shop', sslMode: 'require' };
  plane.config = { apiUrl: 'https://api.example.test' };
});
afterEach(cleanup);

describe('what Studio says about an app and its database (EXC-1660)', () => {
  test('the note says what to do and promises nothing by itself', () => {
    render(<AppsConnectionNote />);
    for (const step of ['only when one of its variables refers to it', "In the app's Variables, add one", "choose this database's DATABASE_URL as its reference", 'deploy the app. There is no connection string to copy into the app.']) {
      expect(note()).toHaveTextContent(step);
    }
    expect(note()).not.toHaveTextContent(/automatic|inject|MongoDB/);
  });

  test.each(['POSTGRESQL', 'MYSQL'] as const)('the Connect tab of %s says the same sentence', async (databaseType) => {
    plane.routes['/provision/p1'] = { projectId: 'p1', orgId: 'org-1', databaseType, status: 'ACTIVE' };
    renderTab(<DbConnectTab project={{ ...database(), databaseType }} />);
    await settle();
    const card = screen.getByRole('region', { name: 'From your apps in this project' });
    expect(within(card).getByTestId('apps-database-url-note')).toHaveTextContent('choose this database\'s DATABASE_URL as its reference');
    expect(screen.getByRole('region', { name: 'Connection details' })).toHaveTextContent('the card for your apps below says how');
    expect(screen.getByRole('region', { name: 'Connection details' })).not.toHaveTextContent(/variables refers|DATABASE_URL reference/);
  });

  test('beside a MongoDB user it says which string the app gets', () => {
    render(<MongoSecret cred={{ username: 'u', password: 'made-up' } as never} hostsApps onDone={() => undefined} />);
    expect(note()).toHaveTextContent('the PostgreSQL connection string, not a MongoDB one');
  });

  test('beside the MongoDB strings of a DocumentDB project it says the same', () => {
    renderTab(<MongoStrings projectId="p1" credentials={{ username: 'u', databaseName: 'shop' } as never} endpoint={undefined} hostsApps />);
    expect(note()).toHaveTextContent('the PostgreSQL connection string, not a MongoDB one');
  });

  test.each([false, true])('who follows the sentence in "Add a service" gets the address, MySQL %s', async (mysql) => {
    const onRows = vi.fn();
    render(<AppVariables rows={[]} databases={[{ ref: 'app', label: 'app', mysql }]} onRows={onRows} onDraft={() => undefined} />);
    expect(screen.getByRole('group', { name: 'Variables' })).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText('New variable name'), 'DATABASE_URL');
    await userEvent.selectOptions(screen.getByLabelText('Reference'), 'Database › DATABASE_URL');
    expect(onRows).toHaveBeenCalledWith([expect.objectContaining({ name: 'DATABASE_URL', kind: 'reference', variable: 'DATABASE_URL' })]);
  });

  test('who follows it in the Variables tab for the second database gets that one', async () => {
    const onSubmit = vi.fn();
    render(<VariableForm databases={[{ ref: 'app', label: 'app', mysql: false }, { ref: 'ledger', label: 'ledger', mysql: true }]} busy={false} onSubmit={onSubmit} />);
    await userEvent.type(screen.getByLabelText('Name'), 'LEDGER_URL');
    await userEvent.selectOptions(screen.getByLabelText('Reference a database variable'), 'ledger → DATABASE_URL');
    await userEvent.click(screen.getByRole('button', { name: 'Add variable' }));
    expect(onSubmit).toHaveBeenCalledWith({ name: 'LEDGER_URL', kind: 'reference', variable: 'DATABASE_URL', source: 'ledger' });
  });

  test('no source of Studio promises the variable by itself', () => {
    expect(Object.keys(sources).length).toBeGreaterThan(300);
    const broken = Object.entries(sources).filter(([, source]) => PROMISES.some((promise) => promise.test(words(source)))).map(([file]) => file);
    expect(broken).toEqual([]);
  });
});
