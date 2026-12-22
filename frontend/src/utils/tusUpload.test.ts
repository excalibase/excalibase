import { beforeEach, describe, expect, test, vi } from 'vitest';
import { api } from '../api/client';
import { TUS_CHUNK_BYTES, TUS_THRESHOLD_BYTES, tusUpload } from './tusUpload';

vi.mock('../api/client', () => ({ api: { post: vi.fn(), patch: vi.fn(), head: vi.fn() } }));

// headerOf reads a request header the client set.
const headerOf = (config: unknown, name: string): string => ((config as { headers?: Record<string, string> }).headers ?? {})[name] ?? '';

const LOCATION = 'https://studio.example.test/api/projects/p1/storage/tus/SEALED_ID';

function bytes(size: number, type = 'video/mp4'): File {
  return new File([new Uint8Array(size)], 'clip.mp4', { type });
}

beforeEach(() => {
  vi.resetAllMocks();
  vi.mocked(api.post).mockResolvedValue({ headers: { location: LOCATION } } as never);
});

describe('tusUpload', () => {
  test('creates the upload with the length and the target, then sends parts that fit the edge', async () => {
    const total = TUS_CHUNK_BYTES * 2 + 5;
    vi.mocked(api.patch).mockImplementation(async (_url, part, config) => {
      const offset = Number(headerOf(config, 'Upload-Offset'));
      return { headers: { 'upload-offset': String(offset + (part as Blob).size) } } as never;
    });
    const progress = vi.fn();
    await tusUpload({ projectId: 'p1', bucket: 'media', key: 'clips/a.mp4', file: bytes(total), onProgress: progress });

    const [url, , config] = vi.mocked(api.post).mock.calls[0];
    expect(url).toBe('/projects/p1/storage/tus');
    expect(headerOf(config, 'Upload-Length')).toBe(String(total));
    expect(headerOf(config, 'Upload-Metadata')).toBe(`bucket ${btoa('media')},key ${btoa('clips/a.mp4')},filetype ${btoa('video/mp4')}`);

    const sizes = vi.mocked(api.patch).mock.calls.map(([, part]) => (part as Blob).size);
    expect(sizes).toEqual([TUS_CHUNK_BYTES, TUS_CHUNK_BYTES, 5]);
    expect(Math.max(...sizes)).toBeLessThan(10 * 1024 * 1024);
    // The follow-up goes through the same client, on the path the server named, never to another origin.
    expect(vi.mocked(api.patch).mock.calls.every(([path]) => path === '/projects/p1/storage/tus/SEALED_ID')).toBe(true);
    expect(progress).toHaveBeenLastCalledWith(total, total);
  });

  test('a failed part is asked about and sent again from the offset the server holds', async () => {
    const file = bytes(TUS_CHUNK_BYTES + 10);
    vi.mocked(api.patch)
      .mockRejectedValueOnce(new Error('network'))
      .mockImplementation(async (_url, part, config) => {
        const offset = Number(headerOf(config, 'Upload-Offset'));
        return { headers: { 'upload-offset': String(offset + (part as Blob).size) } } as never;
      });
    vi.mocked(api.head).mockResolvedValue({ headers: { 'upload-offset': '0' } } as never);
    await tusUpload({ projectId: 'p1', bucket: 'media', key: 'a', file });
    expect(api.head).toHaveBeenCalledTimes(1);
    expect(vi.mocked(api.patch).mock.calls.map(([, , c]) => headerOf(c, 'Upload-Offset'))).toEqual(['0', '0', String(TUS_CHUNK_BYTES)]);
  });

  test('gives up after three failures in a row and says why', async () => {
    vi.mocked(api.patch).mockRejectedValue(new Error('network'));
    vi.mocked(api.head).mockResolvedValue({ headers: { 'upload-offset': '0' } } as never);
    await expect(tusUpload({ projectId: 'p1', bucket: 'media', key: 'a', file: bytes(10) })).rejects.toThrow('network');
    expect(api.patch).toHaveBeenCalledTimes(3);
  });

  test('an answer with no Location is a failure, not a hang', async () => {
    vi.mocked(api.post).mockResolvedValue({ headers: {} } as never);
    await expect(tusUpload({ projectId: 'p1', bucket: 'media', key: 'a', file: bytes(10) })).rejects.toThrow('did not name');
  });

  test('the threshold sits below the server limit for one link', () => {
    expect(TUS_THRESHOLD_BYTES).toBeLessThan(64 * 1024 * 1024);
  });
});
