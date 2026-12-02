import { useState } from 'react';
import { useMutation } from '@tanstack/react-query';
import { api } from '../api/client';
import type { QueryResult, SqlFinding } from '../types/schema';

interface DdlResult {
  success: boolean;
  updateCount?: number;
  error?: string;
  guide?: string;
}

// Only DDL can lock or break a schema, so only it is read before it runs.
const SCHEMA_CHANGE = /\b(create|alter|drop)\b/i;
// A CONCURRENTLY build cannot run inside the transaction the SQL route wraps a run in.
const OUTSIDE_TRANSACTION = /\bconcurrently\b/i;

async function runOutsideTransaction(projectId: string, sql: string): Promise<QueryResult> {
  const res = await api.post<DdlResult>(`/schema/${projectId}/ddl`, { sql });
  const { success, updateCount, error, guide } = res.data;
  if (!success) return { error, guide };
  return { command: 'EXEC', affectedRows: updateCount ?? 0 };
}

export function useExecuteQuery(projectId: string) {
  return useMutation({
    mutationFn: async (query: string) => {
      if (OUTSIDE_TRANSACTION.test(query)) return runOutsideTransaction(projectId, query);
      const res = await api.post<QueryResult>(`/schema/${projectId}/query`, { query });
      return res.data;
    },
  });
}

function useCheckQuery(projectId: string) {
  return useMutation({
    mutationFn: async (query: string) => {
      const res = await api.post<QueryResult>(`/schema/${projectId}/query`, { query, check: true });
      return res.data;
    },
  });
}

export interface HeldQuery {
  text: string;
  advice: SqlFinding[];
  safeQuery?: string;
}

interface RunHandlers {
  onSuccess: (result: QueryResult) => void;
  onError: (error: unknown) => void;
}

// useAdvisedQuery reads schema changes for what they would lock or break
// before running them. It only advises: the held statement can run as
// written, and a check that cannot be made never stops a run.
export function useAdvisedQuery(projectId: string) {
  const execute = useExecuteQuery(projectId);
  const check = useCheckQuery(projectId);
  const [held, setHeld] = useState<HeldQuery | null>(null);

  const run = (text: string, handlers: RunHandlers) => {
    setHeld(null);
    if (!SCHEMA_CHANGE.test(text)) {
      execute.mutate(text, handlers);
      return;
    }
    check.mutate(text, {
      onSuccess: (result) => {
        if (result.advice?.length) setHeld({ text, advice: result.advice, safeQuery: result.safeQuery });
        else execute.mutate(text, handlers);
      },
      onError: () => execute.mutate(text, handlers),
    });
  };

  const runHeld = (handlers: RunHandlers) => {
    if (!held) return;
    const { text } = held;
    setHeld(null);
    execute.mutate(text, handlers);
  };

  return { run, runHeld, held, dismiss: () => setHeld(null), isPending: execute.isPending || check.isPending };
}
