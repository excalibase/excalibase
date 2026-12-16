/// <reference types="node" />
import { readdirSync, readFileSync, statSync } from 'node:fs';
import { join, relative } from 'node:path';
import { describe, expect, it } from 'vitest';

const ROOT = join(__dirname, '..');

// The pages of EXC-762 PR 10: the admin console, and the sign-in-adjacent account pages. They use the Design system's
// tokens only (no raw palette colours) and show loading as skeletons, never a spinner.
const FILES = [
  'components/admin', 'pages/AdminUserDetailPage.tsx', 'pages/HostMonitoringPage.tsx', 'pages/PlatformAdminPage.tsx',
  'pages/SetupPage.tsx', 'pages/OAuthCompletePage.tsx', 'pages/EmailChangeConfirmPage.tsx', 'pages/EmailChangeRevertPage.tsx',
  'pages/AccountDeletionPages.tsx', 'pages/AccountSecurityPage.tsx', 'components/TierConfigTable.tsx',
  'components/StorageBudgetCard.tsx', 'components/SignInProviders.tsx', 'components/ui/v2/PageParts.tsx',
];
const RAW_COLOUR = /\b(?:text|bg|border|ring|from|to)-(?:gray|slate|zinc|red|green|yellow|blue|amber|emerald|orange)-\d{2,3}|\b(?:bg|text)-white\b|#[0-9a-fA-F]{6}\b/;
// The States board: spinners only inside buttons, so a spinner on a line that is not a busy button is a page-level loader.
const SPINNER = /^(?!.*(?:busy|pending|saving|submitting)).*<Loader2\b/im;

function sources(path: string): string[] {
  const full = join(ROOT, path);
  if (statSync(full).isDirectory()) {
    return readdirSync(full).flatMap((name) => sources(join(path, name)));
  }
  return path.endsWith('.tsx') && !path.endsWith('.test.tsx') ? [path] : [];
}

const files = FILES.flatMap(sources);

describe('PR 10 pages use the Design system only', () => {
  it('finds the files', () => expect(files.length).toBeGreaterThan(40));
  it('no raw palette colour', () => {
    const bad = files.filter((f) => RAW_COLOUR.test(readFileSync(join(ROOT, f), 'utf8')));
    expect(bad.map((f) => relative('.', f))).toEqual([]);
  });
  it('no spinner stands in for loading', () => {
    const bad = files.filter((f) => SPINNER.test(readFileSync(join(ROOT, f), 'utf8')));
    expect(bad).toEqual([]);
  });
});
