import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { expect, test } from 'vitest';

// Pages that show one database's own apps. Who asks "which apps read this database" uses useProjectApps: an app is
// filed under the database whose page it was added from, so one list is not the project's.
const OWN_APPS_ONLY = [
  'components/services/v2/PausedByDeletionNotice.tsx', 'components/services/v2/useProjectServices.ts', 'hooks/useHostsApps.ts',
  'pages/AuthSettingsPage.tsx', 'pages/ContainersPage.tsx', 'pages/ProjectVariablesPage.tsx',
];

test('no new place reads the apps of one database as the apps of the project', () => {
  const root = join(process.cwd(), 'src');
  const callers = readdirSync(root, { recursive: true, encoding: 'utf8' })
    .filter((file) => /\.tsx?$/.test(file) && !/\.test\.tsx?$/.test(file))
    .filter((file) => /\buseApps\(/.test(readFileSync(join(root, file), 'utf8')));
  expect(callers.sort()).toEqual(OWN_APPS_ONLY);
});
