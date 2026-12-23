// @vitest-environment node
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { describe, expect, test } from 'vitest';
import { DEFAULT_TIMEOUT_MS, IMPORT_TIMEOUT_MS, PREVIEW_TIMEOUT_MS, PUBLISH_TIMEOUT_MS, timeoutFor } from './requestLimits';

const SERVER = resolve(__dirname, '../../../server-go');
const UNIT_MS = { Second: 1000, Minute: 60_000, Hour: 3_600_000 } as const;

// A duration constant, read from the server's own source so a raised limit fails here.
function serverMs(file: string, name: string): number {
  const source = readFileSync(resolve(SERVER, file), 'utf8');
  const found = new RegExp(`\\b${name}\\s*=\\s*(\\d+)\\s*\\*\\s*time\\.(Second|Minute|Hour)\\b`).exec(source);
  if (!found) throw new Error(`${name} is not in ${file} as N * time.Unit`);
  return Number(found[1]) * UNIT_MS[found[2] as keyof typeof UNIT_MS];
}

// Every route outside the server's ordinary deadline, or working past it: what the server may take, and where it says so.
const LONG: ReadonlyArray<readonly [string, string, number]> = (() => {
  const turn = 'internal/handler/function_deploy_lock.go';
  const functions = serverMs(turn, 'deployLockWait') + serverMs(turn, 'turnWork') + serverMs(turn, 'turnRestore');
  const mysqlUpgrade = serverMs('internal/provisioner/mysql.go', 'defaultMySQLReadyTimeout');
  const recreate = serverMs('internal/handler/admin_tenant_containers.go', 'recreateWithin');
  const isolation = serverMs('internal/service/db_isolation.go', 'isolationMoveTimeout');
  return [
    ['post', '/projects/p1/functions', functions],
    ['delete', '/projects/p1/functions/hello', functions],
    ['post', '/projects/p1/functions/secrets', functions],
    ['delete', '/projects/p1/functions/secrets/API_KEY', functions],
    ['post', '/provision/p1/upgrade', mysqlUpgrade],
    ['post', '/admin/tenant-containers/net-raw/recreate', recreate],
    ['post', '/admin/db-isolation/p1/isolate', isolation],
  ];
})();

const requestDeadline = () => serverMs('cmd/server/wire_router.go', 'requestDeadline');

describe('the browser outlasts the server', () => {
  test('by default, for every ordinary route', () => {
    expect(DEFAULT_TIMEOUT_MS).toBeGreaterThan(requestDeadline());
  });

  test('for a statement on the longest plan', () => {
    const plans = [...readFileSync(resolve(SERVER, 'internal/config/tiers.go'), 'utf8').matchAll(/StatementTimeout:\s*"(\d+)s"/g)];
    expect(plans.length).toBeGreaterThan(0);
    for (const [, seconds] of plans) expect(timeoutFor('post', '/schema/p1/query')).toBeGreaterThan(Number(seconds) * 1000);
  });

  test.each(LONG)('%s %s', (method, url, server) => {
    expect(timeoutFor(method, url)).toBeGreaterThan(server);
  });

  test('for a site publish and a table import', () => {
    expect(PUBLISH_TIMEOUT_MS).toBeGreaterThan(serverMs('internal/sites/service.go', 'MaxDeployDuration'));
    expect(IMPORT_TIMEOUT_MS).toBeGreaterThan(serverMs('internal/handler/table_import.go', 'importDeadline'));
    // The preview route has no server deadline; it only has to be longer than an ordinary request.
    expect(PREVIEW_TIMEOUT_MS).toBeGreaterThan(requestDeadline());
  });

  test('a single host takes a backup inside the request, with no server limit', () => {
    expect(timeoutFor('post', '/provision/p1/backup/trigger')).toBeGreaterThanOrEqual(30 * 60_000);
  });

  test('a read of the same address keeps the default', () => {
    expect(timeoutFor('get', '/projects/p1/functions')).toBe(DEFAULT_TIMEOUT_MS);
    expect(timeoutFor('get', '/provision/p1')).toBe(DEFAULT_TIMEOUT_MS);
  });
});
