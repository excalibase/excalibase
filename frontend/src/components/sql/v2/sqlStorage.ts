import type { QueryResult } from '../../../types/schema';

// The same keys the v1 editor uses, so a person's tabs and history survive the switch.
const TABS_KEY = 'sql_editor_tabs';
const HISTORY_KEY = 'sql_editor_history';
export const MAX_HISTORY = 20;

export interface SqlTab {
  readonly id: string;
  readonly title: string;
  readonly content: string;
  readonly result: QueryResult | null;
}

const firstTab = (): SqlTab[] => [{ id: '1', title: 'Query 1', content: 'SELECT * FROM users;', result: null }];

export function loadTabs(): SqlTab[] {
  try {
    const saved = JSON.parse(localStorage.getItem(TABS_KEY) || '[]');
    return Array.isArray(saved) && saved.length > 0 ? saved : firstTab();
  } catch {
    return firstTab();
  }
}

export function saveTabs(tabs: readonly SqlTab[]): void {
  try {
    localStorage.setItem(TABS_KEY, JSON.stringify(tabs.map((tab) => ({ ...tab, result: null }))));
  } catch {
    // Storage is a convenience: a full or blocked store must not stop a query.
  }
}

export function loadHistory(): string[] {
  try {
    const saved = JSON.parse(localStorage.getItem(HISTORY_KEY) || '[]');
    return Array.isArray(saved) ? saved : [];
  } catch {
    return [];
  }
}

export function saveHistory(history: readonly string[]): void {
  try {
    localStorage.setItem(HISTORY_KEY, JSON.stringify(history.slice(0, MAX_HISTORY)));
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
