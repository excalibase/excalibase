import { test, expect, type Page } from '@playwright/test';
import { join } from 'node:path';
import { loginAs, mockProject } from './helpers';

const SOURCE = `id: daily-report
name: Daily report
inputs:
  - id: day
    type: STRING
    required: true
tasks:
  - id: fetch
    type: log
    message: reading {{ inputs.day }}
  - id: report
    type: log
    dependsOn: [fetch]
    message: done
`;
const WORKFLOW = { id: 'wf_1', slug: 'daily-report', name: 'Daily report', currentRevision: 2, enabled: true, createdAt: '2026-12-20T10:00:00Z', updatedAt: '2026-12-21T10:00:00Z' };
const DEFINITION = { inputs: [{ id: 'day', type: 'STRING', required: true }], tasks: [{ key: 'fetch', type: 'log' }, { key: 'report', type: 'log', dependsOn: ['fetch'] }] };
const RUN = { id: 'wfx_1', workflowId: 'wf_1', revision: 2, state: 'FAILED', trigger: 'manual', startedBy: 'admin', error: 'task report failed', createdAt: '2026-12-22T10:00:00Z', startedAt: '2026-12-22T10:00:01Z', endedAt: '2026-12-22T10:00:05Z' };
const task = (id: string, key: string, state: string, extra: object) => ({ id, key, type: 'log', state, startedAt: '2026-12-22T10:00:01Z', endedAt: '2026-12-22T10:00:02Z',
  attempts: [{ number: 1, state, startedAt: '2026-12-22T10:00:01Z', endedAt: '2026-12-22T10:00:02Z' }], ...extra });
const DETAIL = {
  execution: RUN, inputs: { day: 'monday' },
  tasks: [task('t1', 'fetch', 'SUCCESS', { outputs: { rows: 3 } }), task('t2', 'report', 'FAILED', { error: 'boom' })],
  history: [{ taskRunId: 't2', attempt: 1, from: 'RUNNING', to: 'FAILED', actor: 'system', at: '2026-12-22T10:00:02Z' }],
};

async function shot(page: Page, name: string) {
  const dir = process.env.STUDIO_SHOTS;
  if (dir) await page.screenshot({ path: join(dir, `${name}.png`), fullPage: true, animations: 'disabled' });
}

async function studio(page: Page, enabled = true) {
  const sent: string[] = [];
  await page.route(/^https?:\/\/[^/]+\/api\//, (route) => route.fulfill({ status: 404, json: { error: 'not found' } }));
  await loginAs(page);
  await mockProject(page);
  await page.route('**/api/config', (route) => route.fulfill({ json: { deploymentMode: 'cloud', features: { workflows: enabled } } }));
  await page.route('**/api/projects/test-project/workflow**', (route) => {
    const url = new URL(route.request().url());
    const path = url.pathname.replace('/api/projects/test-project/', '');
    const method = route.request().method();
    sent.push(`${method} ${path}`);
    if (path === 'workflows/validate') return route.fulfill({ json: { valid: false, problems: [{ line: 9, path: 'tasks[0].type', message: 'unknown type "lg"' }] } });
    if (path === 'workflows/wf_1/executions') return route.fulfill({ status: 201, json: RUN });
    if (path === 'workflows/') return route.fulfill({ json: { workflows: [WORKFLOW] } });
    if (path === 'workflows/wf_1/revisions') {
      return route.fulfill({ json: { revisions: [
        { revision: 2, createdBy: 'admin', createdAt: '2026-12-21T10:00:00Z', source: SOURCE },
        { revision: 1, createdBy: 'admin', createdAt: '2026-12-20T10:00:00Z', source: SOURCE.replace('message: done', 'message: finished') },
      ] } });
    }
    if (path === 'workflows/wf_1/revisions/2') return route.fulfill({ json: { revision: 2, source: SOURCE, definition: DEFINITION } });
    if (path === 'workflows/wf_1') return route.fulfill({ json: { ...WORKFLOW, source: SOURCE, definition: DEFINITION } });
    if (path === 'workflow-executions/') return route.fulfill({ json: { executions: [RUN] } });
    if (path === 'workflow-executions/wfx_1') return route.fulfill({ json: DETAIL });
    if (path === 'workflow-executions/wfx_1/logs') return route.fulfill({ json: { logs: [{ taskKey: 'fetch', attempt: 1, state: 'SUCCESS', log: 'reading monday' }] } });
    return route.fulfill({ status: 404, json: { error: 'not found' } });
  });
  return sent;
}

test('list, runs, editor, run dialog and run view', async ({ page }) => {
  const sent = await studio(page);
  await page.goto('/project/test-project/workflows');
  await expect(page.getByRole('link', { name: 'Daily report' })).toBeVisible();
  await shot(page, '1-workflows-list');
  await page.getByRole('tab', { name: 'Runs' }).click();
  await expect(page.getByRole('link', { name: 'wfx_1' })).toBeVisible();
  await shot(page, '2-runs-list');
  await page.getByRole('tab', { name: 'Workflows' }).click();
  await page.getByRole('link', { name: 'Daily report' }).click();
  await expect(page.getByTestId('workflow-source')).toContainText('daily-report');
  await page.getByRole('button', { name: 'Check' }).click();
  await expect(page.getByTestId('workflow-problems')).toContainText('Line 9');
  await page.getByRole('button', { name: 'Compare revision 1' }).click();
  await expect(page.getByTestId('workflow-diff')).toContainText('finished');
  await shot(page, '3-editor-problems-diff');
  await page.getByRole('button', { name: 'Run', exact: true }).click();
  await page.getByLabel('day (STRING, required)').fill('monday');
  await shot(page, '4-run-dialog');
  await page.getByRole('button', { name: 'Start run' }).click();
  await expect(page.getByRole('heading', { level: 1, name: 'Run wfx_1' })).toBeVisible();
  await expect(page.getByText('after fetch')).toBeVisible();
  await page.getByRole('button', { name: 'Show fetch' }).click();
  await expect(page.getByTestId('task-detail')).toContainText('reading monday');
  await shot(page, '5-run-view');
  expect(sent).toContain('POST workflows/wf_1/executions');
});

test('on a phone the run view stacks without sideways scrolling', async ({ page }) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await studio(page);
  await page.goto('/project/test-project/workflow-runs/wfx_1');
  await expect(page.getByText('after fetch')).toBeVisible();
  await shot(page, '6-run-view-phone');
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test('with the feature off the page explains itself and calls nothing', async ({ page }) => {
  const sent = await studio(page, false);
  await page.goto('/project/test-project/workflows');
  await expect(page.getByTestId('feature-unavailable')).toBeVisible();
  await shot(page, '7-feature-off');
  expect(sent).toEqual([]);
});
