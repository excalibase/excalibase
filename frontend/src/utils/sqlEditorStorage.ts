// Where the SQL editor keeps a person's tabs and history: one set per person and project, so a shared
// browser never shows one person's queries to the next, nor one project's to another. Shared by the
// editor and by sign-out, which has to forget them.
const PREFIX = 'sql_editor.v2.';
// The keys the editor used before they were scoped; they held anyone's queries, so they are only ever dropped.
const LEGACY_KEYS = ['sql_editor_tabs', 'sql_editor_history'];

export const sqlTabsKey = (userId: string, projectId: string): string => `${PREFIX}${userId}.${projectId}.tabs`;
export const sqlHistoryKey = (userId: string, projectId: string): string => `${PREFIX}${userId}.${projectId}.history`;

export function clearSqlEditorState(): void {
  try {
    const keys: string[] = [...LEGACY_KEYS];
    for (let i = 0; i < localStorage.length; i++) {
      const key = localStorage.key(i);
      if (key?.startsWith(PREFIX)) keys.push(key);
    }
    for (const key of keys) localStorage.removeItem(key);
  } catch {
    // Browser storage is blocked: there is nothing kept to drop.
  }
}
