// How long the browser waits for each request. It must always be longer than the server takes, or the server's own
// answer (which says what happened) never arrives. requestLimits.test.ts reads the server's limits from server-go
// and fails when one here is not above it.

const SECONDS = 1000;
const MINUTES = 60 * SECONDS;

// An ordinary route: the server ends it after 2 minutes (requestDeadline, cmd/server/wire_router.go).
export const DEFAULT_TIMEOUT_MS = 135 * SECONDS;
// Site deploys and rollbacks hold a 15 minute lease (MaxDeployDuration, internal/sites/service.go).
export const PUBLISH_TIMEOUT_MS = 16 * MINUTES;
// The server loads a table for up to 15 minutes (importDeadline, internal/handler/table_import.go).
export const IMPORT_TIMEOUT_MS = 16 * MINUTES;
// A preview uploads up to 20 MiB and has no server deadline.
export const PREVIEW_TIMEOUT_MS = 5 * MINUTES;

interface LongRequest {
  readonly methods: readonly string[];
  readonly path: RegExp;
  readonly ms: number;
}

const LONG_REQUESTS: readonly LongRequest[] = [
  // A change to a function waits its turn (2 minutes) and then works for 90 + 30 seconds (function_deploy_lock.go).
  { methods: ['post', 'put', 'delete'], path: /^\/projects\/[^/]+\/functions(\/.*)?$/, ms: 270 * SECONDS },
  // A MySQL minor upgrade answers once the servers are on the new image, within 10 minutes (provisioner/mysql.go).
  { methods: ['post'], path: /^\/provision\/[^/]+\/upgrade$/, ms: 11 * MINUTES },
  // Recreating a container has 15 minutes (recreateWithin, admin_tenant_containers.go).
  { methods: ['post'], path: /^\/admin\/tenant-containers\/net-raw\/recreate$/, ms: 16 * MINUTES },
  // A database move has 3 minutes, its put-back included (isolationMoveTimeout, service/db_isolation.go).
  { methods: ['post'], path: /^\/admin\/db-isolation\/[^/]+\/[^/]+$/, ms: 4 * MINUTES },
  // A single host streams the whole backup inside this request and sets no limit of its own.
  { methods: ['post'], path: /^\/provision\/[^/]+\/backup\/trigger$/, ms: 30 * MINUTES },
];

export function timeoutFor(method: string, url: string): number {
  const path = url.split('?')[0];
  const long = LONG_REQUESTS.find((r) => r.methods.includes(method.toLowerCase()) && r.path.test(path));
  return long?.ms ?? DEFAULT_TIMEOUT_MS;
}
