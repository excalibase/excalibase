import { beforeEach, describe, expect, test, vi } from 'vitest';
import { renderHook, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import type { ReactNode } from 'react';
import axios from 'axios';
import { api } from '../api/client';
import { TUS_THRESHOLD_BYTES, tusUpload } from '../utils/tusUpload';
import { useUploadFile } from './useStorage';

vi.mock('../api/client', () => ({ api: { post: vi.fn(), get: vi.fn() } }));
vi.mock('../utils/tusUpload', async (importOriginal) => ({ ...(await importOriginal<typeof import('../utils/tusUpload')>()), tusUpload: vi.fn() }));
vi.mock('axios', async (importOriginal) => {
  const real = await importOriginal<typeof import('axios')>();
  return { ...real, default: { ...real.default, put: vi.fn() } };
});

const wrapper = ({ children }: { children: ReactNode }) => (
  <QueryClientProvider client={new QueryClient({ defaultOptions: { mutations: { retry: false } } })}>{children}</QueryClientProvider>
);

function file(size: number): File {
  const f = new File(['x'], 'a.bin', { type: 'application/octet-stream' });
  Object.defineProperty(f, 'size', { value: size });
  return f;
}

beforeEach(() => {
  vi.resetAllMocks();
  vi.mocked(api.post).mockImplementation(async (url: string) => {
    if (url.endsWith('/upload-url')) {
      return { data: { uploadId: 'upl_1', url: 'https://api.example.test/storage/v1/object/upload/p1/media/upl_1?sig=x', method: 'PUT', headers: { 'Content-Type': 'application/octet-stream' } } } as never;
    }
    return { data: { key: 'a.bin', size: 1 } } as never;
  });
  vi.mocked(axios.put).mockResolvedValue({ data: '' } as never);
  vi.mocked(api.get).mockResolvedValue({ data: { key: 'a.bin', size: 99 } } as never);
});

describe('useUploadFile', () => {
  test('a small file is sent to the link on our own host and confirmed', async () => {
    const { result } = renderHook(() => useUploadFile('p1', 'media'), { wrapper });
    result.current.mutate({ file: file(1000), key: 'a.bin' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(axios.put).toHaveBeenCalledWith(expect.stringContaining('/storage/v1/object/upload/p1/media/upl_1'), expect.anything(), expect.anything());
    expect(tusUpload).not.toHaveBeenCalled();
    expect(api.post).toHaveBeenCalledWith('/projects/p1/storage/buckets/media/confirm-upload', { key: 'a.bin', uploadId: 'upl_1' });
  });

  test('a file over the threshold goes up in parts and asks for no upload link', async () => {
    const { result } = renderHook(() => useUploadFile('p1', 'media'), { wrapper });
    result.current.mutate({ file: file(TUS_THRESHOLD_BYTES + 1), key: 'a.bin' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(tusUpload).toHaveBeenCalledTimes(1);
    expect(api.post).not.toHaveBeenCalled();
    expect(axios.put).not.toHaveBeenCalled();
    expect(result.current.data).toEqual({ key: 'a.bin', size: 99 });
  });

  test('a file exactly at the threshold still uses the link', async () => {
    const { result } = renderHook(() => useUploadFile('p1', 'media'), { wrapper });
    result.current.mutate({ file: file(TUS_THRESHOLD_BYTES), key: 'a.bin' });
    await waitFor(() => expect(result.current.isSuccess).toBe(true));
    expect(tusUpload).not.toHaveBeenCalled();
  });

  test('a failed part reports the step that failed', async () => {
    vi.mocked(tusUpload).mockRejectedValue(new Error('network'));
    const { result } = renderHook(() => useUploadFile('p1', 'media'), { wrapper });
    result.current.mutate({ file: file(TUS_THRESHOLD_BYTES + 1), key: 'a.bin' });
    await waitFor(() => expect(result.current.isError).toBe(true));
    expect(result.current.error?.message).toBe('while sending the file to storage: network');
  });
});
