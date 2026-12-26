// How far along a part of the product is, and the sentence that says what that means.
export type Stage = 'alpha' | 'beta';

export interface StageNote {
  readonly stage: Stage;
  readonly note: string;
}

// Said where a customer chooses Apps or Functions and on their own pages.
export const APPS_STAGE: StageNote = { stage: 'alpha', note: 'Apps are in alpha, an early stage: things can change or stop working for a while, so do not run anything important on them yet.' };
export const FUNCTIONS_STAGE: StageNote = { stage: 'beta', note: 'Functions are in beta. They work, and we are still improving them.' };
