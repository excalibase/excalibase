import { create } from 'zustand';
import { useAuthStore } from '../../../../stores/auth-store';
import { holdReload } from '../../../../utils/reloadSafety';
import type { TypedVariable } from './VariableForm';

// A change also holds what the page showed when it was begun; a secret is only its dots.
export interface KeptVariable extends TypedVariable {
  readonly was?: string;
}

interface VariableDrafts {
  // By project and app a variable typed and not added yet, by project, app and name a change not saved yet. In this page's memory only.
  readonly typed: Readonly<Record<string, KeptVariable | undefined>>;
  readonly keep: (key: string, typed: KeptVariable | undefined) => void;
  // The app is deleted: nothing typed for it can be saved any more.
  readonly forget: (projectId: string, appId: string) => void;
}

export const draftKey = (projectId: string, appId: string): string => `${projectId}/${appId}`;
export const editKey = (projectId: string, appId: string, name: string): string => `${draftKey(projectId, appId)}/${name}`;

// The variables of one app that have a change not saved yet.
export const unsavedEdits = (typed: VariableDrafts['typed'], projectId: string, appId: string): string[] => {
  const start = editKey(projectId, appId, '');
  return Object.keys(typed).filter((key) => key.startsWith(start) && typed[key]).map((key) => key.slice(start.length));
};

export const useVariableDrafts = create<VariableDrafts>((set) => ({
  typed: {},
  keep: (key, typed) => set((state) => ({ typed: { ...state.typed, [key]: typed } })),
  // With nothing to forget the state stays the same one: the panel calls this again after each draw once its app is gone.
  forget: (projectId, appId) => set((state) => {
    const left = Object.entries(state.typed).filter(([key]) => key !== draftKey(projectId, appId) && !key.startsWith(editKey(projectId, appId, '')));
    return left.length === Object.keys(state.typed).length ? state : { typed: Object.fromEntries(left) };
  }),
}));

// A typed secret does not outlive the person who typed it.
useAuthStore.subscribe((state, before) => {
  if (state.user?.id !== before.user?.id) useVariableDrafts.setState({ typed: {} });
});

// What is typed is in this page's memory only: Studio does not reload by itself over it, and the browser asks first.
const warn = (event: BeforeUnloadEvent) => {
  // The session has ended (api/client.ts): the page must go, with the secret typed in it.
  if (localStorage.getItem('auth_user') === null) return;
  event.preventDefault();
  event.returnValue = '';
};
let release: (() => void) | undefined;
useVariableDrafts.subscribe(({ typed }) => {
  const unsaved = Object.values(typed).some(Boolean);
  if (unsaved && !release) {
    release = holdReload();
    window.addEventListener('beforeunload', warn);
  } else if (!unsaved && release) {
    release();
    release = undefined;
    window.removeEventListener('beforeunload', warn);
  }
});
