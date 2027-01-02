import { create } from 'zustand';
import { useAuthStore } from '../../../../stores/auth-store';
import type { TypedVariable } from './VariableForm';

interface VariableDrafts {
  // By project and app: a variable typed on the Variables tab and not added yet. In this page's memory only.
  readonly typed: Readonly<Record<string, TypedVariable | undefined>>;
  readonly keep: (key: string, typed: TypedVariable | undefined) => void;
}

export const draftKey = (projectId: string, appId: string): string => `${projectId}/${appId}`;

export const useVariableDrafts = create<VariableDrafts>((set) => ({
  typed: {},
  keep: (key, typed) => set((state) => ({ typed: { ...state.typed, [key]: typed } })),
}));

// A typed secret does not outlive the person who typed it.
useAuthStore.subscribe((state, before) => {
  if (state.user?.id !== before.user?.id) useVariableDrafts.setState({ typed: {} });
});
