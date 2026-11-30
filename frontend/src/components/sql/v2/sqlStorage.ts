import type { QueryResult } from '../../../types/schema';
import { sqlHistoryKey, sqlTabsKey } from '../../../utils/sqlEditorStorage';

export const MAX_HISTORY = 20;

export interface SqlTab {
  readonly id: string;
  readonly title: string;
  readonly content: string;
  readonly result: QueryResult | null;
}

const firstTab = (): SqlTab[] => [{ id: '1', title: 'Query 1', content: 'SELECT * FROM users;', result: null }];

// One person's tabs and history in one project.
export interface SqlScope {
  readonly userId: string;
  readonly projectId: string;
}

export function loadTabs(scope: SqlScope): SqlTab[] {
  try {
    const saved = JSON.parse(localStorage.getItem(sqlTabsKey(scope.userId, scope.projectId)) || '[]');
    return Array.isArray(saved) && saved.length > 0 ? saved : firstTab();
  } catch {
    return firstTab();
  }
}

export function saveTabs(scope: SqlScope, tabs: readonly SqlTab[]): void {
  try {
    localStorage.setItem(sqlTabsKey(scope.userId, scope.projectId), JSON.stringify(tabs.map((tab) => ({ ...tab, result: null }))));
  } catch {
    // Storage is a convenience: a full or blocked store must not stop a query.
  }
}

export function loadHistory(scope: SqlScope): string[] {
  try {
    const saved = JSON.parse(localStorage.getItem(sqlHistoryKey(scope.userId, scope.projectId)) || '[]');
    return Array.isArray(saved) ? saved : [];
  } catch {
    return [];
  }
}

export function saveHistory(scope: SqlScope, history: readonly string[]): void {
  try {
    localStorage.setItem(sqlHistoryKey(scope.userId, scope.projectId), JSON.stringify(history.slice(0, MAX_HISTORY)));
  } catch {
    // See saveTabs.
  }
}

// The quoted name of a table in the project's engine.
export function quoteName(name: string, mysql: boolean): string {
  const quote = mysql ? '`' : '"';
  return `${quote}${name.replaceAll(quote, quote + quote)}${quote}`;
}

export function selectAllFrom(table: string, mysql: boolean): string {
  return `SELECT * FROM ${quoteName(table, mysql)} LIMIT 100;`;
}
