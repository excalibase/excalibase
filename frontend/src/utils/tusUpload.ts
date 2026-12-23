import { api } from '../api/client';

// Resumable upload (tus 1.0.0) through our own host. A file too big for one
// upload link goes up in parts, each a request of its own that fits the edge's
// body limit; the server records the object when the last part lands.

// A file over this goes up in parts. The server's single-link limit is 64 MiB.
export const TUS_THRESHOLD_BYTES = 32 * 1024 * 1024;
// Each part stays under the 10 MiB the edge takes for a request to /api.
export const TUS_CHUNK_BYTES = 8 * 1024 * 1024;
const TUS_VERSION = '1.0.0';
const MAX_ATTEMPTS = 3;
// A server copy that stopped mid-part keeps the upload for up to a minute; these waits outlast it.
const HELD_WAITS_MS = [2_000, 5_000, 10_000, 20_000, 30_000];

const b64 = (text: string) => btoa(String.fromCodePoint(...new TextEncoder().encode(text)));

export interface TusUploadArgs {
  projectId: string;
  bucket: string;
  key: string;
  file: File;
  onProgress?: (sent: number, total: number) => void;
}

// pathOf is the path of a Location header relative to the API's base, so a
// follow-up request goes through the same client and the same cookie.
function pathOf(location: string): string {
  const url = new URL(location, window.location.href);
  return url.pathname.replace(/^\/api/, '') + url.search;
}

const rawBody = [(data: unknown) => data];

async function currentOffset(path: string): Promise<number> {
  const head = await api.head(path, { headers: { 'Tus-Resumable': TUS_VERSION } });
  return Number(head.headers['upload-offset'] ?? 0);
}

// waitFor is how long to wait before the next try after this many failures in a
// row, or undefined to give up. A lost connection, a held upload or a server
// failure can pass with time; any other refusal is not waited on.
function waitFor(err: unknown, failures: number): number | undefined {
  const status = (err as { response?: { status?: number } }).response?.status;
  const passing = status === undefined || status === 409 || status === 423 || status >= 500;
  if (passing) return HELD_WAITS_MS[failures - 1];
  return failures < MAX_ATTEMPTS ? 0 : undefined;
}

const sleep = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));

// tusUpload sends the file and resolves when the server has recorded it. A part
// that fails is asked about (HEAD, for the offset the server holds) and sent
// again, after a wait when waiting can help.
export async function tusUpload({ projectId, bucket, key, file, onProgress }: TusUploadArgs): Promise<void> {
  const created = await api.post(`/projects/${projectId}/storage/tus`, null, {
    headers: {
      'Tus-Resumable': TUS_VERSION,
      'Upload-Length': String(file.size),
      'Upload-Metadata': `bucket ${b64(bucket)},key ${b64(key)},filetype ${b64(file.type || 'application/octet-stream')}`,
    },
  });
  const location = created.headers['location'];
  if (!location) throw new Error('the server did not name the upload');
  const path = pathOf(location);

  let offset = 0;
  let failures = 0;
  let asking = false; // the offset is not known since the last failure
  while (offset < file.size) {
    try {
      if (asking) {
        offset = await currentOffset(path);
        asking = false;
        continue;
      }
      const part = file.slice(offset, Math.min(offset + TUS_CHUNK_BYTES, file.size));
      const sent = await api.patch(path, part, {
        headers: { 'Tus-Resumable': TUS_VERSION, 'Upload-Offset': String(offset), 'Content-Type': 'application/offset+octet-stream' },
        transformRequest: rawBody,
      });
      offset = Number(sent.headers['upload-offset'] ?? offset + part.size);
      failures = 0;
      onProgress?.(offset, file.size);
    } catch (err) {
      failures += 1;
      const wait = waitFor(err, failures);
      if (wait === undefined) throw err;
      await sleep(wait);
      asking = true;
    }
  }
}
