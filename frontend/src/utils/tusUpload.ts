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

// tusUpload sends the file and resolves when the server has recorded it. A part
// that fails is asked about once (HEAD, for the offset the server holds) and
// sent again, up to three times.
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
  while (offset < file.size) {
    const part = file.slice(offset, Math.min(offset + TUS_CHUNK_BYTES, file.size));
    try {
      const sent = await api.patch(path, part, {
        headers: { 'Tus-Resumable': TUS_VERSION, 'Upload-Offset': String(offset), 'Content-Type': 'application/offset+octet-stream' },
        transformRequest: rawBody,
      });
      offset = Number(sent.headers['upload-offset'] ?? offset + part.size);
      failures = 0;
      onProgress?.(offset, file.size);
    } catch (err) {
      failures += 1;
      if (failures >= MAX_ATTEMPTS) throw err;
      offset = await currentOffset(path);
    }
  }
}
