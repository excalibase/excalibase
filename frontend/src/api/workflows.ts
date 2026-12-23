import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from './client';

// Workflows of a project and their runs (EXC-296). The server scopes every call to the project.
export interface Workflow {
  id: string;
  slug: string;
  name: string;
  currentRevision: number;
  enabled: boolean;
  createdAt: string;
  updatedAt: string;
}

export interface WorkflowInput {
  id: string;
  type: 'STRING' | 'INT' | 'FLOAT' | 'BOOL' | 'JSON' | 'DATE';
  required?: boolean;
  default?: unknown;
}

export interface DefinitionTask {
  key: string;
  type: string;
  dependsOn?: string[];
}

export interface Definition {
  inputs?: WorkflowInput[];
  tasks?: DefinitionTask[];
  errors?: DefinitionTask[];
}

export interface WorkflowDetail extends Workflow {
  source: string;
  definition?: Definition;
}

export interface Revision {
  revision: number;
  createdBy: string;
  createdAt: string;
  source: string;
  definition?: Definition;
}

export interface Problem {
  line?: number;
  path: string;
  message: string;
}

export interface Validation {
  valid: boolean;
  problems?: Problem[];
  tasks?: DefinitionTask[];
}

export type RunState = 'QUEUED' | 'RUNNING' | 'PAUSED' | 'KILLING' | 'SUCCESS' | 'WARNING' | 'FAILED' | 'KILLED';

export interface WorkflowExecution {
  id: string;
  workflowId: string;
  revision: number;
  state: RunState;
  trigger: string;
  startedBy: string;
  error?: string;
  createdAt: string;
  startedAt?: string;
  endedAt?: string;
}

export interface Attempt {
  number: number;
  state: string;
  error?: string;
  startedAt: string;
  endedAt?: string;
}

export interface TaskRun {
  id: string;
  key: string;
  type: string;
  errorHandler?: boolean;
  state: string;
  reason?: string;
  error?: string;
  outputs?: unknown;
  startedAt?: string;
  endedAt?: string;
  attempts: Attempt[];
}

export interface HistoryEntry {
  taskRunId?: string;
  attempt?: number;
  from?: string;
  to: string;
  reason?: string;
  actor: string;
  at: string;
}

export interface ExecutionDetail {
  execution: WorkflowExecution;
  inputs: Record<string, unknown>;
  tasks: TaskRun[];
  history: HistoryEntry[];
}

export interface TaskLog {
  taskKey: string;
  attempt: number;
  state: string;
  log: string;
}

const LIVE_MS = 3000;
export const isLive = (state: RunState | undefined) => state === 'QUEUED' || state === 'RUNNING' || state === 'PAUSED' || state === 'KILLING';

const base = (projectId: string) => `/projects/${projectId}`;
const workflowsPath = (projectId: string) => `${base(projectId)}/workflows`;
const onePath = (projectId: string, id: string) => `${workflowsPath(projectId)}/${encodeURIComponent(id)}`;
const runPath = (projectId: string, id: string) => `${base(projectId)}/workflow-executions/${encodeURIComponent(id)}`;

export const useWorkflows = (projectId: string) =>
  useQuery({
    queryKey: ['workflows', projectId],
    queryFn: async () => (await api.get<{ workflows: Workflow[] }>(`${workflowsPath(projectId)}/`)).data.workflows,
    retry: false,
  });

export const useWorkflow = (projectId: string, id: string) =>
  useQuery({
    queryKey: ['workflows', projectId, id],
    queryFn: async () => (await api.get<WorkflowDetail>(onePath(projectId, id))).data,
    enabled: !!id,
    retry: false,
  });

export const useRevisions = (projectId: string, id: string) =>
  useQuery({
    queryKey: ['workflows', projectId, id, 'revisions'],
    queryFn: async () => (await api.get<{ revisions: Revision[] }>(`${onePath(projectId, id)}/revisions`)).data.revisions,
    enabled: !!id,
    retry: false,
  });

export const useRevision = (projectId: string, id: string, revision: number) =>
  useQuery({
    queryKey: ['workflows', projectId, id, 'revisions', revision],
    queryFn: async () => (await api.get<Revision>(`${onePath(projectId, id)}/revisions/${revision}`)).data,
    enabled: !!id && revision > 0,
    retry: false,
  });

export interface RunFilter {
  readonly workflowId?: string;
  readonly state?: string;
  readonly trigger?: string;
}

export const useRuns = (projectId: string, filter: RunFilter) => {
  const query = new URLSearchParams(Object.entries(filter).filter((entry): entry is [string, string] => !!entry[1])).toString();
  return useQuery({
    queryKey: ['workflow-runs', projectId, query],
    queryFn: async () =>
      (await api.get<{ executions: WorkflowExecution[] }>(`${base(projectId)}/workflow-executions/${query ? `?${query}` : ''}`)).data.executions,
    refetchInterval: (state) => (state.state.data?.some((run) => isLive(run.state)) ? LIVE_MS : false),
    retry: false,
  });
};

export const useRun = (projectId: string, id: string) =>
  useQuery({
    queryKey: ['workflow-runs', projectId, 'one', id],
    queryFn: async () => (await api.get<ExecutionDetail>(runPath(projectId, id))).data,
    refetchInterval: (state) => (isLive(state.state.data?.execution.state) ? LIVE_MS : false),
    retry: false,
  });

export const useRunLogs = (projectId: string, id: string, enabled: boolean, live: boolean) =>
  useQuery({
    queryKey: ['workflow-runs', projectId, 'logs', id],
    queryFn: async () => (await api.get<{ logs: TaskLog[] }>(`${runPath(projectId, id)}/logs`)).data.logs,
    enabled,
    refetchInterval: live ? LIVE_MS : false,
    retry: false,
  });

export const useCheckWorkflow = (projectId: string) =>
  useMutation({
    mutationFn: async (source: string) => (await api.post<Validation>(`${workflowsPath(projectId)}/validate`, { source })).data,
  });

export const useSaveWorkflow = (projectId: string, id: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (source: string) =>
      id
        ? (await api.put<WorkflowDetail>(onePath(projectId, id), { source })).data
        : (await api.post<WorkflowDetail>(`${workflowsPath(projectId)}/`, { source })).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['workflows', projectId] }),
  });
};

export const useSetWorkflowEnabled = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async ({ id, enabled }: { id: string; enabled: boolean }) =>
      (await api.post(`${onePath(projectId, id)}/${enabled ? 'enable' : 'disable'}`, undefined)).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['workflows', projectId] }),
  });
};

export const useDeleteWorkflow = (projectId: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async (id: string) => (await api.delete(onePath(projectId, id))).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['workflows', projectId], exact: true }),
  });
};

export const useStartRun = (projectId: string, id: string) =>
  useMutation({
    mutationFn: async ({ inputs, key }: { inputs: Record<string, unknown>; key: string }) =>
      (await api.post<WorkflowExecution>(`${onePath(projectId, id)}/executions`, { inputs }, { headers: { 'Idempotency-Key': key } })).data,
  });

export const useStopRun = (projectId: string, id: string) => {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: async () => (await api.post(`${runPath(projectId, id)}/kill`)).data,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: ['workflow-runs', projectId] }),
  });
};
