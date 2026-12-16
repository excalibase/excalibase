import { useRef, useState } from 'react';
import { useDeleteObject, useDownloadURL, useUploadFile } from '../../../../hooks/useStorage';
import { serverErrorMessage } from '../../../../utils/serverError';

// How many files go up at once.
const UPLOAD_LANES = 3;

export interface Problem {
  readonly id: number;
  readonly text: string;
}

// Upload, download and delete of one bucket's objects, with each failure kept as its own message.
export function useObjectActions(projectId: string, bucket: string) {
  const upload = useUploadFile(projectId, bucket);
  const removeObject = useDeleteObject(projectId, bucket);
  const download = useDownloadURL(projectId, bucket);
  const [problems, setProblems] = useState<Problem[]>([]);
  const nextId = useRef(0);

  const fail = (what: string, err: unknown) => {
    nextId.current += 1;
    const problem = { id: nextId.current, text: `${what}: ${serverErrorMessage(err, 'no reason given')}` };
    setProblems((previous) => [...previous, problem]);
  };

  const uploadAll = async (files: File[], prefix: string) => {
    setProblems([]);
    const queue = [...files];
    const lane = async (): Promise<void> => {
      const file = queue.shift();
      if (!file) return;
      try {
        await upload.mutateAsync({ file, key: `${prefix}${file.name}` });
      } catch (err) {
        fail(`Upload of ${file.name} failed`, err);
      }
      return lane();
    };
    await Promise.all(Array.from({ length: Math.min(UPLOAD_LANES, files.length) }, lane));
  };

  const open = async (key: string) => {
    setProblems([]);
    try {
      globalThis.open((await download.mutateAsync(key)).url, '_blank', 'noopener');
    } catch (err) {
      fail(`Download of ${key} failed`, err);
    }
  };

  const remove = async (key: string) => {
    setProblems([]);
    try {
      await removeObject.mutateAsync(key);
    } catch (err) {
      fail(`Delete of ${key} failed`, err);
    }
  };

  return { problems, uploading: upload.isPending, uploadAll, open, remove };
}
