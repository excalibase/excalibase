import { describe, test, expect } from 'vitest';

// A customer of the hosted service does not have an "install". These say it only where one they run
// themselves is meant: a single host, their own organization setup, or the staff console.
const SELF_HOSTED_OR_STAFF = [
  '/components/admin/',
  '/pages/admin',
  '/pages/OrgsPage.tsx',
  '/pages/provision/NoOrgNotes.tsx',
  '/components/layout/v2/NoOrganization.tsx',
  '/components/create/v2/NewProjectForm.tsx',
  '/components/StorageBudgetCard.tsx',
  '/components/ConnectSnippets.tsx',
  '/components/services/v2/connect/ConnectApiCard.tsx',
  '/components/services/v2/functions/FunctionDetail.tsx',
  '/components/onboarding/OnboardingPage.tsx',
  '/components/containers/DeployReportPanel.tsx',
];

const sources = import.meta.glob<string>(['../**/*.{ts,tsx}', '!../**/*.test.{ts,tsx}', '!../test/**'], { query: '?raw', import: 'default', eager: true });

const lines = Object.entries(sources).flatMap(([file, text]) =>
  text.split('\n').filter((line) => !/^\s*(\/\/|\/\*|\*|\{\/\*)/.test(line)).map((line) => ({ file: file.replace('..', ''), line })));

const saying = (words: RegExp) => lines.filter(({ line }) => words.test(line)).map(({ file, line }) => `${file}: ${line.trim()}`);

describe('words a customer reads', () => {
  test('reads the sources', () => {
    expect(lines.length).toBeGreaterThan(1000);
  });

  test('no "on this install" outside what only a self-hosted or staff reader sees', () => {
    const found = saying(/\b(this|the) install(ation)?\b/i).filter((hit) => !SELF_HOSTED_OR_STAFF.some((path) => hit.startsWith(path)));
    expect(found).toEqual([]);
  });

  test.each([/Connection Credentials on the/, /once surge billing/, /does not parse/])('nothing says %s', (words) => {
    expect(saying(words)).toEqual([]);
  });
});
