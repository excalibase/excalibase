import type { DefinitionTask, TaskRun } from '../../../../api/workflows';

export interface GraphNode {
  readonly task: TaskRun;
  readonly after: readonly string[];
}

// The tasks in columns: a task sits one column after the deepest one it depends on.
export function columns(tasks: readonly TaskRun[], definition: readonly DefinitionTask[]): GraphNode[][] {
  const after = new Map(definition.map((t) => [t.key, t.dependsOn ?? []]));
  const depths = new Map<string, number>();
  const depth = (key: string, seen: ReadonlySet<string>): number => {
    const known = depths.get(key);
    if (known !== undefined) return known;
    if (seen.has(key)) return 0;
    const next = new Set(seen).add(key);
    const found = Math.max(0, ...(after.get(key) ?? []).map((up) => depth(up, next) + 1));
    depths.set(key, found);
    return found;
  };
  const result: GraphNode[][] = [];
  for (const task of tasks) {
    const column = depth(task.key, new Set());
    result[column] = [...(result[column] ?? []), { task, after: after.get(task.key) ?? [] }];
  }
  return result.filter(Boolean);
}
