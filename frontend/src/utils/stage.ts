// How far along a part of the product is, and the sentence that says what that means.
export type Stage = 'alpha' | 'beta';
export const STAGE_WORDS: Readonly<Record<Stage, string>> = { alpha: 'Alpha', beta: 'Beta' };

export interface StageNote {
  readonly stage: Stage;
  readonly note: string;
}

// Said where a customer chooses MySQL and on a MySQL database's own panel.
export const MYSQL_STAGE: StageNote = { stage: 'alpha', note: 'MySQL is in alpha, an early stage. Things can change, so do not keep important data in it yet. For production, we recommend Postgres. After one very large change, you can restore to a moment before it or to a backup taken after it.' };
// Said where a customer chooses Apps or Functions and on their own pages.
export const APPS_STAGE: StageNote = { stage: 'alpha', note: 'Apps are in alpha, an early stage: things can change or stop working for a while, so do not run anything important on them yet.' };
export const FUNCTIONS_STAGE: StageNote = { stage: 'beta', note: 'Functions are in beta. They work, and we are still improving them. Test a change before you rely on it.' };
